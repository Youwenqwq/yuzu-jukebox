// Package room 实现房间 actor：每个房间一个 goroutine，
// 所有操作经 inbound channel 串行处理，零锁。
//
// 播放状态是纯函数模型：PositionMs + UpdatedAt + Playing + Rate，
// 任何观察者据此与服务器时钟推算一致的位置；系统内不存在"当前进度"字段。
package room

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/url"
	"sync"
	"time"

	"github.com/youwenqwq/yuzu-jukebox/internal/auth"
	"github.com/youwenqwq/yuzu-jukebox/internal/cache"
	"github.com/youwenqwq/yuzu-jukebox/internal/provider"
	"github.com/youwenqwq/yuzu-jukebox/internal/store"
)

// LyricsPrewarmer 异步歌词预热抽象（由 lyrics.Service 实现，避免包环依赖）。
type LyricsPrewarmer interface {
	Prewarm(ctx context.Context, track provider.Track)
}

// ClientConn 是房间对 WS 客户端的抽象（由 wsapi 实现，避免包环依赖）。
type ClientConn interface {
	ID() string
	Identity() auth.Identity
	// Send 非阻塞；客户端发送缓冲满时由实现方断开。
	Send(msg any)
	// Interests 声明本连接要订阅的房间状态流。
	// 普通 Client / Integration 会话应返回 InterestAll；
	// Headless Player 只返回 InterestPlayback。
	Interests() RoomInterest
}

// RoomInterest 是房间状态广播的订阅位集。
type RoomInterest uint8

const (
	InterestPlayback RoomInterest = 1 << iota
	InterestQueue
	InterestRadio
	InterestListeners

	// InterestAll 是普通会话的默认订阅：完整房间状态。
	InterestAll = InterestPlayback | InterestQueue | InterestRadio | InterestListeners
)

// Has 报告 interest 是否包含 flag 中的全部位。
func (i RoomInterest) Has(flag RoomInterest) bool {
	return i&flag == flag
}

// QueueEntry 队列条目。StreamURL 仅在下发给具体客户端时填充（按身份签发票据）。
// Album/CoverURL/SourceURL/Contributors 为曲目层富字段（入队时快照）；
// CoverURL 存源站原始地址，广播时改写为服务端代理路径。
// SizeBytes/BitrateKbps 仅当前播放条目在广播时填充（物理层，来自缓存索引）。
type QueueEntry struct {
	EntryID       string                 `json:"entry_id"`
	TrackRef      string                 `json:"track_ref"`
	Title         string                 `json:"title"`
	Artist        string                 `json:"artist"`
	DurationMs    int64                  `json:"duration_ms"`
	Album         string                 `json:"album,omitempty"`
	CoverURL      string                 `json:"cover_url,omitempty"`
	SourceURL     string                 `json:"source_url,omitempty"`
	Contributors  []provider.Contributor `json:"contributors,omitempty"`
	RequestedBy   string                 `json:"requested_by"`
	RequesterName string                 `json:"requester_name"`
	AddedAt       int64                  `json:"added_at"`
	StreamURL     string                 `json:"stream_url,omitempty"`
	SizeBytes     int64                  `json:"size_bytes,omitempty"`
	BitrateKbps   int                    `json:"bitrate_kbps,omitempty"`
}

// EntryFromTrack 以入队快照语义从 Track 构造队列条目。
func EntryFromTrack(t provider.Track, requestedBy string) QueueEntry {
	return QueueEntry{
		EntryID: NewEntryID(), TrackRef: t.Ref.String(), Title: t.Title,
		Artist: t.Artist, DurationMs: t.DurationMs, Album: t.Album,
		CoverURL: t.CoverURL, SourceURL: t.SourceURL,
		Contributors: append([]provider.Contributor(nil), t.Contributors...),
		RequestedBy:  requestedBy, AddedAt: time.Now().UnixMilli(),
	}
}

// Playback 播放状态五元组（权威）。
//
// PositionMs 可以为负：切歌时房间把新曲目的 position 0 排在未来
// 「UpdatedAt + |PositionMs|」时刻（起播提前量，见 Policy.StartLeadMs），
// 推算出的 should_be 在这段窗口内为负，语义是「还有 |should_be| ms 开播」。
// 客户端应在此期间完成装载并保持暂停，到点开声；渲染进度条时钳到 0。
type Playback struct {
	Current    *QueueEntry `json:"current"`
	PositionMs int64       `json:"position_ms"`
	UpdatedAt  int64       `json:"updated_at"`
	Playing    bool        `json:"playing"`
	Rate       float64     `json:"rate"`
}

// DefaultStartLeadMs 默认起播提前量。取值覆盖典型的「WS 投递 + HTTP 首字节 +
// demux + 音频设备灌注」链路：低于此值仍会吃掉头部，高于此值曲间静默开始可闻。
const DefaultStartLeadMs = 600

// NowPlayingSummary 是大厅目录可公开的当前播放裁剪信息。
// 它不含 track_ref、requested_by 或按身份签发的 stream_url。
// PositionMs 与 Playback 同源，起播提前量窗口内为负——渲染方钳到 0。
type NowPlayingSummary struct {
	Title      string  `json:"title"`
	Artist     string  `json:"artist"`
	DurationMs int64   `json:"duration_ms"`
	CoverURL   string  `json:"cover_url"`
	PositionMs int64   `json:"position_ms"`
	UpdatedAt  int64   `json:"updated_at"`
	Playing    bool    `json:"playing"`
	Rate       float64 `json:"rate"`
}

// DirectorySnapshot 是 actor 内存态在大厅目录中的非敏感摘要。
type DirectorySnapshot struct {
	ListenerCount int
	NowPlaying    *NowPlayingSummary
}

// ListenerSnapshot 是房间快照中的已连接听众。
type ListenerSnapshot struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// RadioSnapshot 是房间当前电台绑定的只读投影。
type RadioSnapshot struct {
	Source      string `json:"source"`
	Description string `json:"description"`
	Finite      bool   `json:"finite"`
	Shuffle     bool   `json:"shuffle"`
	Once        bool   `json:"once"`
}

// Snapshot 是与进房广播同源的房间完整状态。返回值不引用 actor 内部可变数据。
type Snapshot struct {
	Playback  Playback           `json:"playback"`
	Queue     []QueueEntry       `json:"queue"`
	Radio     *RadioSnapshot     `json:"radio"`
	Listeners []ListenerSnapshot `json:"listeners"`
}

// EntryTicket 是某个队列条目所有者的短期取流凭证。条目可以是当前播放、
// 起播就绪窗口中或待播队列中的任意一条；StreamURL 为服务端相对路径。
type EntryTicket struct {
	EntryID    string
	TrackRef   string
	DurationMs int64
	StreamURL  string
	ExpiresAt  time.Time
}

type actKind int

const (
	actJoin actKind = iota
	actLeave
	actQueueSync
	actAdd
	actRemove
	actMove
	actClear
	actPause
	actResume
	actSeek
	actSkip
	actTimerEnd
	actStartReady // 音频就绪结果：验证代次与条目后才开播
	actPlayerMetrics
	actRadioPlay
	actRadioStop
	actSetPolicy
	actDirectorySnapshot
	actSnapshot
	actEntryTicket
	actLyricsChanged
)

type action struct {
	kind       actKind
	client     ClientConn
	actor      auth.Identity
	entry      QueueEntry
	entries    []QueueEntry // 批量入队（actAdd；非空时优先于 entry）
	entryID    string
	removeAny  bool
	toIndex    int
	posMs      int64
	timerID    uint64
	ref        string
	updatedAt  int64
	generation uint64
	err        error
	clientID   string
	metrics    PlayerMetrics
	// radio
	source           string
	shuffle          bool
	once             bool
	policyRaw        string
	result           chan error
	snapshot         chan DirectorySnapshot
	stateSnapshot    chan Snapshot
	includeStreamURL bool
	ticket           chan entryTicketResult
}

type entryTicketResult struct {
	ticket EntryTicket
	err    error
}

var (
	ErrQueueEmpty        = errors.New("queue is empty")
	ErrEntryNotFound     = errors.New("queue entry not found")
	ErrInvalidQueueIndex = errors.New("to_index out of range")
	ErrNoPlayback        = errors.New("nothing is playing")
	ErrForbidden         = errors.New("forbidden")
)

// radioState 电台模式状态（运行时，不落库）。
type radioState struct {
	id          uint64
	src         provider.TrackSource
	spec        string
	description string
	finite      bool
	shuffle     bool
	once        bool
}

type radioSourceRequest struct {
	id      uint64
	spec    string
	shuffle bool
	once    bool
	reply   chan error
}

type radioSourceResult struct {
	request radioSourceRequest
	src     provider.TrackSource
	err     error
}

type radioRefillResult struct {
	radioID   uint64
	spec      string
	limit     int
	tracks    []provider.Track
	exhausted bool
	err       error
}

type Room struct {
	ID        string
	Name      string
	policyRaw string
	access    *roomAccess

	st    *store.Store
	authm *auth.Manager
	cache *cache.Cache
	reg   *provider.Registry

	prewarmerMu sync.RWMutex
	prewarmer   LyricsPrewarmer

	inbound chan action
	done    chan struct{} // Run 退出时关闭，阻断后续调用
}

func New(id, name, passwordHash, policyRaw string, st *store.Store, authm *auth.Manager, c *cache.Cache, reg *provider.Registry) *Room {
	mode := AccessModeOpen
	if passwordHash != "" {
		mode = AccessModeStaticPassword
	}
	return newPersistentRoom(store.Room{
		ID: id, Name: name, PasswordHash: passwordHash, AccessMode: string(mode),
		CodePeriodSeconds: DefaultCodePeriodSeconds, PolicyJSON: policyRaw,
	}, nil, st, authm, c, reg)
}

func newPersistentRoom(row store.Room, codeKey []byte, st *store.Store, authm *auth.Manager, c *cache.Cache, reg *provider.Registry) *Room {
	mode := AccessMode(row.AccessMode)
	if mode == "" {
		mode = AccessModeOpen
		if row.PasswordHash != "" {
			mode = AccessModeStaticPassword
		}
	}
	config := AccessConfig{
		Mode: mode, PasswordHash: row.PasswordHash, CodePeriodSeconds: row.CodePeriodSeconds,
		TrustedRoles: row.TrustedRoles,
	}
	return &Room{
		ID: row.ID, Name: row.Name, policyRaw: row.PolicyJSON,
		access: newRoomAccess(row.ID, row.CreatedAt, codeKey, config),
		st:     st, authm: authm, cache: c, reg: reg,
		inbound: make(chan action, 64),
		done:    make(chan struct{}),
	}
}

// PolicyRaw 当前策略 JSON（供 REST 展示）。
func (r *Room) PolicyRaw() string { return r.policyRaw }

// SetLyricsPrewarmer 配置异步歌词预热器（可在 Room 启动前后安全调用）。
func (r *Room) SetLyricsPrewarmer(p LyricsPrewarmer) {
	r.prewarmerMu.Lock()
	r.prewarmer = p
	r.prewarmerMu.Unlock()
}

func (r *Room) lyricsPrewarmer() LyricsPrewarmer {
	r.prewarmerMu.RLock()
	p := r.prewarmer
	r.prewarmerMu.RUnlock()
	return p
}

// BroadcastLyricsChanged 通知房间 actor：若当前正在播放 trackRef，则向
// InterestPlayback 订阅者广播 lyrics.changed。非阻塞投递，房间已关闭时直接忽略。
func (r *Room) BroadcastLyricsChanged(trackRef string, updatedAt int64) {
	if trackRef == "" {
		return
	}
	a := action{kind: actLyricsChanged, ref: trackRef, updatedAt: updatedAt}
	select {
	case r.inbound <- a:
	case <-r.done:
	default:
		timer := time.NewTimer(50 * time.Millisecond)
		defer timer.Stop()
		select {
		case r.inbound <- a:
		case <-r.done:
		case <-timer.C:
		}
	}
}

// CheckAccessCredential validates the credential required to enter this Room.
func (r *Room) CheckAccessCredential(credential string) bool {
	return r.access.check(credential, time.Now())
}

func (r *Room) AccessConfig() AccessConfig {
	return r.access.load()
}

// ApplyAccessConfig makes a validated, persisted access configuration live.
func (r *Room) ApplyAccessConfig(config AccessConfig) error {
	return r.access.set(config)
}

func (r *Room) CurrentAccessCode() (AccessCode, error) {
	return r.access.currentCode(time.Now())
}

// ErrRoomClosed 房间 actor 已停止（房间被删除）。
var ErrRoomClosed = errors.New("room closed")

func (r *Room) call(a action) error {
	a.result = make(chan error, 1)
	select {
	case r.inbound <- a:
	case <-r.done:
		return ErrRoomClosed
	}
	select {
	case err := <-a.result:
		return err
	case <-r.done:
		return ErrRoomClosed
	}
}

func (r *Room) Join(c ClientConn) {
	select {
	case r.inbound <- action{kind: actJoin, client: c}:
	case <-r.done:
	}
}

// SyncQueue serializes a fresh revisioned queue baseline through the actor.
func (r *Room) SyncQueue(c ClientConn) error {
	return r.call(action{kind: actQueueSync, client: c})
}

func (r *Room) Leave(c ClientConn) {
	select {
	case r.inbound <- action{kind: actLeave, client: c}:
	case <-r.done:
	}
}

// PlayerMetrics 播放端上报的同步遥测。
type PlayerMetrics struct {
	DriftMs    int64 // 最近一次实测漂移（mpv 读数 - should_be）
	BaselineMs int64 // 已学习的输出延迟基线
	LoadMs     int64 // 最近一次装载耗时（收到 playback.changed → 读数可用）
}

// ReportPlayerMetrics 播放端遥测入口；通道满或房间关闭时丢弃。
func (r *Room) ReportPlayerMetrics(clientID string, m PlayerMetrics) {
	select {
	case <-r.done:
		return
	default:
	}
	select {
	case r.inbound <- action{kind: actPlayerMetrics, clientID: clientID, metrics: m}:
	case <-r.done:
	default:
	}
}

// AddFor 带策略校验的点歌：队列总上限与按身份（kind/role）的待播上限
// 在 actor 内检查，与队列状态读取天然串行。电台补充不经过此路径。
func (r *Room) AddFor(id auth.Identity, e QueueEntry) error {
	return r.call(action{kind: actAdd, actor: id, entry: e})
}

// AddBatchFor 原子批量点歌：整体预校验（max_queue 与按身份限额均按批量后
// 投影值计算），任一不通过则一条不加；全部通过按顺序队尾追加。
func (r *Room) AddBatchFor(id auth.Identity, entries []QueueEntry) error {
	if len(entries) == 0 {
		return nil
	}
	return r.call(action{kind: actAdd, actor: id, entries: entries})
}

// Remove 无条件移除待播条目。调用方必须已经完成 controller 授权。
func (r *Room) Remove(entryID string) error {
	return r.call(action{kind: actRemove, entryID: entryID, removeAny: true})
}

// RemoveFor 仅允许条目所有者移除。controller 授权由 control.Service 统一处理。
// 所有权校验在 actor 内完成，与队列状态读取天然串行。
func (r *Room) RemoveFor(id auth.Identity, entryID string) error {
	return r.call(action{kind: actRemove, entryID: entryID, actor: id})
}
func (r *Room) Move(entryID string, to int) error {
	return r.call(action{kind: actMove, entryID: entryID, toIndex: to})
}

// ClearQueue atomically clears the pending queue. Playback and radio binding are unchanged.
func (r *Room) ClearQueue() error {
	return r.call(action{kind: actClear})
}
func (r *Room) Pause() error             { return r.call(action{kind: actPause}) }
func (r *Room) Resume() error            { return r.call(action{kind: actResume}) }
func (r *Room) SeekTo(posMs int64) error { return r.call(action{kind: actSeek, posMs: posMs}) }
func (r *Room) Skip() error              { return r.call(action{kind: actSkip}) }

// PlayRadio 让房间进入电台模式：绑定曲目源，队列见底自动补充。
func (r *Room) PlayRadio(sourceSpec string, shuffle, once bool) error {
	return r.call(action{kind: actRadioPlay, source: sourceSpec, shuffle: shuffle, once: once})
}

// StopRadio 退出电台模式（队列已有内容继续播）。
func (r *Room) StopRadio() error { return r.call(action{kind: actRadioStop}) }

// SetPolicy 热更新房间策略：校验 → 落库 → actor 内生效。
func (r *Room) SetPolicy(raw string) error {
	return r.call(action{kind: actSetPolicy, policyRaw: raw})
}

// DirectorySnapshot 串行读取 actor 的听众数与播放五元组摘要。
func (r *Room) DirectorySnapshot() (DirectorySnapshot, error) {
	ch := make(chan DirectorySnapshot, 1)
	select {
	case r.inbound <- action{kind: actDirectorySnapshot, snapshot: ch}:
	case <-r.done:
		return DirectorySnapshot{}, ErrRoomClosed
	}
	select {
	case snapshot := <-ch:
		return snapshot, nil
	case <-r.done:
		return DirectorySnapshot{}, ErrRoomClosed
	}
}

// Snapshot 同步读取与进房广播同源的完整状态，但不把查询者加入听众。
func (r *Room) Snapshot(id auth.Identity) (Snapshot, error) {
	return r.snapshot(id, true)
}

// SnapshotWithoutStreamURL returns the same projection without issuing a stream
// ticket. The control boundary uses it for callers not admitted to protected rooms.
func (r *Room) SnapshotWithoutStreamURL(id auth.Identity) (Snapshot, error) {
	return r.snapshot(id, false)
}

// EntryTicketFor issues a short-lived stream ticket for one entry owned by id.
// The entry may be current, pending, or inside the start readiness window.
func (r *Room) EntryTicketFor(id auth.Identity, entryID string) (EntryTicket, error) {
	ch := make(chan entryTicketResult, 1)
	select {
	case r.inbound <- action{kind: actEntryTicket, actor: id, entryID: entryID, ticket: ch}:
	case <-r.done:
		return EntryTicket{}, ErrRoomClosed
	}
	select {
	case result := <-ch:
		return result.ticket, result.err
	case <-r.done:
		return EntryTicket{}, ErrRoomClosed
	}
}

func (r *Room) snapshot(id auth.Identity, includeStreamURL bool) (Snapshot, error) {
	ch := make(chan Snapshot, 1)
	select {
	case r.inbound <- action{
		kind: actSnapshot, actor: id, stateSnapshot: ch, includeStreamURL: includeStreamURL,
	}:
	case <-r.done:
		return Snapshot{}, ErrRoomClosed
	}
	select {
	case snapshot := <-ch:
		return snapshot, nil
	case <-r.done:
		return Snapshot{}, ErrRoomClosed
	}
}

// Run 是 actor 主循环。阻塞直到 ctx 取消（进程退出或房间被删除）。
func (r *Room) Run(ctx context.Context) {
	defer close(r.done)
	queue, resumed := r.loadQueue()
	var queueRevision uint64
	var playback *Playback
	var startPending *QueueEntry
	var startGeneration uint64
	var startCancel context.CancelFunc
	cancelStart := func() {
		startGeneration++
		if startCancel != nil {
			startCancel()
			startCancel = nil
		}
	}
	defer cancelStart()
	var radio *radioState
	sourceResults := make(chan radioSourceResult, 1)
	refillResults := make(chan radioRefillResult, 1)
	var sourceSeq uint64
	var desiredSourceID uint64
	var desiredSourceSpec string
	var sourceInFlight bool
	var queuedSource *radioSourceRequest
	var refillInFlight bool
	var refillPendingStart bool
	var refillPendingReason string
	clients := map[string]ClientConn{}
	policy, err := ParsePolicy(r.policyRaw)
	if err != nil {
		log.Printf("room %s: invalid stored policy, using empty: %v", r.ID, err)
	}
	loadSamples := make(map[string]playerLoadSample)
	effectiveLeadMs := func() int64 {
		return policy.effectiveLeadMs(loadSamples, time.Now())
	}

	var timer *time.Timer
	var timerSeq uint64 // 防止过期 timer 回调在新状态上触发

	nowMs := func() int64 { return time.Now().UnixMilli() }

	// position 由五元组推算此刻位置（毫秒）
	position := func(pb *Playback, now int64) int64 {
		if pb.Playing {
			return pb.PositionMs + int64(float64(now-pb.UpdatedAt)*pb.Rate)
		}
		return pb.PositionMs
	}

	queueRows := func(next []QueueEntry) ([]store.QueueRow, error) {
		rows := make([]store.QueueRow, len(next))
		for i, e := range next {
			contrib, err := json.Marshal(e.Contributors)
			if err != nil {
				return nil, err
			}
			rows[i] = store.QueueRow{
				EntryID: e.EntryID, TrackRef: e.TrackRef, Title: e.Title,
				Artist: e.Artist, DurationMs: e.DurationMs,
				Album: e.Album, CoverURL: e.CoverURL, SourceURL: e.SourceURL,
				ContributorsJSON: string(contrib),
				RequestedBy:      e.RequestedBy, AddedAt: e.AddedAt,
				RequesterName: e.RequesterName,
			}
		}
		return rows, nil
	}

	// broadcast 只推送给声明了对应 interest 的连接。
	// 新状态流必须选明确 interest，避免默认打到所有连接。
	broadcast := func(interest RoomInterest, build func(c ClientConn) any) {
		for _, c := range clients {
			if !c.Interests().Has(interest) {
				continue
			}
			c.Send(build(c))
		}
	}

	cloneEntry := func(entry QueueEntry) QueueEntry {
		cloned := entry
		cloned.Contributors = append([]provider.Contributor(nil), entry.Contributors...)
		return cloned
	}

	playbackSnapshot := func(id auth.Identity, includeStreamURL bool) Playback {
		pb := Playback{Rate: 1.0}
		if playback != nil {
			pb = *playback
		}
		if pb.Current != nil {
			cur := cloneEntry(*pb.Current)
			if includeStreamURL {
				cur.StreamURL = r.streamURL(id, cur.TrackRef)
			} else {
				cur.StreamURL = ""
			}
			if cur.CoverURL != "" {
				cur.CoverURL = "/api/v1/cover/" + url.PathEscape(cur.TrackRef)
			}
			pb.Current = &cur
		}
		return pb
	}

	queueEntrySnapshot := func(entry QueueEntry) QueueEntry {
		entry = cloneEntry(entry)
		if entry.CoverURL != "" {
			entry.CoverURL = "/api/v1/cover/" + url.PathEscape(entry.TrackRef)
		}
		return entry
	}

	queueSnapshot := func() []QueueEntry {
		q := make([]QueueEntry, len(queue))
		for i, entry := range queue {
			q[i] = queueEntrySnapshot(entry)
		}
		return q
	}

	sendQueueSnapshot := func(c ClientConn) error {
		messages, err := QueueSnapshotMessages(queueRevision, queueSnapshot())
		if err != nil {
			return err
		}
		for _, message := range messages {
			c.Send(message)
		}
		return nil
	}

	wireQueuePatchOps := func(ops []QueuePatchOp) []QueuePatchOp {
		wire := make([]QueuePatchOp, len(ops))
		for i, op := range ops {
			wire[i] = op
			if op.Item != nil {
				item := queueEntrySnapshot(*op.Item)
				wire[i].Item = &item
			}
		}
		return wire
	}

	// persistQueue 把「当前曲目 + 待播队列」整体落库。当前曲目保留在 room_queue 中
	// 并由 current_entry_id 标记游标，重启能从它本身续播。
	// 线上的 queue 表示不变，仍只含待播条目。
	persistQueue := func(current *QueueEntry, next []QueueEntry) error {
		entries, currentEntryID := next, ""
		if current != nil {
			currentEntryID = current.EntryID
			entries = append([]QueueEntry{*current}, next...)
		}
		rows, err := queueRows(entries)
		if err != nil {
			return err
		}
		return r.st.ReplaceQueue(ctx, r.ID, currentEntryID, rows)
	}

	// commitQueueWithCurrent 在切歌时使用：此刻游标要指向新曲目，而 playback
	// 尚未推进（推进前先落库，失败时房间状态保持不变）。
	commitQueueWithCurrent := func(current *QueueEntry, next []QueueEntry, ops []QueuePatchOp) error {
		nextRevision := queueRevision + 1
		messages, err := QueuePatchMessages(queueRevision, nextRevision, wireQueuePatchOps(ops))
		if err != nil {
			return err
		}
		if err := persistQueue(current, next); err != nil {
			return err
		}
		queue = next
		queueRevision = nextRevision
		for _, message := range messages {
			message := message
			broadcast(InterestQueue, func(ClientConn) any { return message })
		}
		return nil
	}

	// commitQueue 用于不改变当前曲目的队列变更（增删移清）。
	commitQueue := func(next []QueueEntry, ops []QueuePatchOp) error {
		var current *QueueEntry
		if playback != nil {
			current = playback.Current
		}
		if startPending != nil {
			current = startPending
		}
		return commitQueueWithCurrent(current, next, ops)
	}

	queueAddOps := func(entries []QueueEntry, start int) []QueuePatchOp {
		ops := make([]QueuePatchOp, len(entries))
		for i := range entries {
			item := entries[i]
			ops[i] = QueuePatchOp{Op: QueueOpAdd, Index: start + i, Item: &item}
		}
		return ops
	}

	queueRemoveOps := func(entries []QueueEntry) []QueuePatchOp {
		ops := make([]QueuePatchOp, len(entries))
		for i, entry := range entries {
			ops[i] = QueuePatchOp{Op: QueueOpRemove, EntryID: entry.EntryID}
		}
		return ops
	}

	listenersSnapshot := func() []ListenerSnapshot {
		listeners := make([]ListenerSnapshot, 0, len(clients))
		for _, c := range clients {
			if !c.Interests().Has(InterestListeners) {
				continue
			}
			id := c.Identity()
			listeners = append(listeners, ListenerSnapshot{ID: id.ID, Name: id.Name})
		}
		return listeners
	}

	radioSnapshot := func() *RadioSnapshot {
		if radio == nil {
			return nil
		}
		return &RadioSnapshot{
			Source: radio.spec, Description: radio.description, Finite: radio.finite,
			Shuffle: radio.shuffle, Once: radio.once,
		}
	}

	snapshotFor := func(id auth.Identity, includeStreamURL bool) Snapshot {
		return Snapshot{
			Playback:  playbackSnapshot(id, includeStreamURL),
			Queue:     queueSnapshot(),
			Radio:     radioSnapshot(),
			Listeners: listenersSnapshot(),
		}
	}

	playbackMsg := func(c ClientConn) any {
		return map[string]any{"type": "playback.changed", "data": playbackSnapshot(c.Identity(), true)}
	}

	listenersMsg := func() any {
		return map[string]any{
			"type": "listeners.changed",
			"data": map[string]any{"listeners": listenersSnapshot()},
		}
	}

	radioMsg := func() any {
		return map[string]any{"type": "radio.changed", "data": map[string]any{"radio": radioSnapshot()}}
	}

	// stopRadio 退出电台并广播
	stopRadio := func() {
		radio = nil
		broadcast(InterestRadio, func(ClientConn) any { return radioMsg() })
	}

	// Source construction and batch fetching can perform sidecar HTTP requests.
	// Workers post back to buffered channels so the actor remains responsive.
	startSourceConstruction := func(request radioSourceRequest) {
		sourceInFlight = true
		go func() {
			sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			src, err := NewSourceFromSpec(sctx, request.spec, r.st, r.reg, request.shuffle, request.once)
			cancel()
			result := radioSourceResult{request: request, src: src, err: err}
			select {
			case sourceResults <- result:
			case <-ctx.Done():
			}
		}()
	}

	// refill schedules at most one fetch. pendingStart records that an advance
	// found an empty queue; only the result handler may complete that advance.
	refill := func(pendingStart bool, reason string) {
		if pendingStart && !refillPendingStart {
			refillPendingStart = true
			refillPendingReason = reason
		}
		if radio == nil || refillInFlight {
			return
		}
		batchSize := 10
		if policy.MaxQueue > 0 {
			batchSize = min(batchSize, policy.MaxQueue-len(queue))
			if batchSize <= 0 {
				return
			}
		}
		seed := provider.TrackRef("")
		if playback != nil && playback.Current != nil {
			seed = provider.TrackRef(playback.Current.TrackRef)
		} else if startPending != nil {
			seed = provider.TrackRef(startPending.TrackRef)
		}
		active := radio
		refillInFlight = true
		go func() {
			bctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			tracks, exhausted, err := active.src.NextBatch(bctx, batchSize, seed)
			cancel()
			result := radioRefillResult{
				radioID: active.id, spec: active.spec, limit: batchSize,
				tracks: tracks, exhausted: exhausted, err: err,
			}
			select {
			case refillResults <- result:
			case <-ctx.Done():
			}
		}()
	}

	// scheduleEnd 按剩余时长设置自然结束 timer
	scheduleEnd := func() {
		if timer != nil {
			timer.Stop()
			timer = nil
		}
		if playback == nil || !playback.Playing || playback.Current == nil || playback.Current.DurationMs <= 0 {
			return
		}
		remaining := playback.Current.DurationMs - position(playback, nowMs())
		if remaining < 0 {
			remaining = 0
		}
		timerSeq++
		seq := timerSeq
		timer = time.AfterFunc(time.Duration(remaining)*time.Millisecond, func() {
			select {
			case r.inbound <- action{kind: actTimerEnd, timerID: seq}:
			case <-ctx.Done():
			}
		})
	}

	// finishCurrent 记录当前或等待就绪条目的历史；未开播条目不触发 scrobble。
	finishCurrent := func(reason string, now int64) {
		cur := startPending
		if cur == nil && playback != nil {
			cur = playback.Current
		}
		if cur == nil {
			return
		}
		_ = r.st.AddPlayHistory(ctx, r.ID, cur.TrackRef, cur.Title, cur.Artist, cur.RequestedBy,
			cur.AddedAt, now, reason)
		r.authm.RevokeTrack(cur.TrackRef)
		if startPending != nil {
			return
		}
		pid, id, err := provider.TrackRef(cur.TrackRef).Split()
		if err != nil {
			return
		}
		p, ok := r.reg.Get(pid)
		if !ok {
			return
		}
		rep, ok := p.(provider.PlayReporter)
		if !ok {
			return
		}
		owner, ok, err := r.st.GetCredentialOwner(ctx, pid)
		if err != nil || !ok || owner.PrincipalID == "" || cur.RequestedBy != owner.PrincipalID {
			return
		}

		playedMs := position(playback, now)
		if playedMs < 0 {
			playedMs = 0
		}
		totalMs := cur.DurationMs
		threshold := int64(240_000)
		if totalMs > 0 && totalMs/2 < threshold {
			threshold = totalMs / 2
		}
		if playedMs < threshold {
			return
		}

		principalID := cur.RequestedBy
		target := cur.TrackRef
		roomID := r.ID
		st := r.st
		go func(
			rep provider.PlayReporter,
			id string,
			playedMs, totalMs int64,
			principalID, target, roomID string,
		) {
			cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := rep.ReportPlay(cctx, id, playedMs, totalMs)
			cancel()
			if err != nil {
				log.Printf("[room %s] scrobble %s: %v", roomID, target, err)
			}
			detailValue := struct {
				PlayedMs int64  `json:"played_ms"`
				TotalMs  int64  `json:"total_ms"`
				OK       bool   `json:"ok"`
				Error    string `json:"error,omitempty"`
			}{
				PlayedMs: playedMs,
				TotalMs:  totalMs,
				OK:       err == nil,
			}
			if err != nil {
				detailValue.Error = err.Error()
			}
			detail, _ := json.Marshal(detailValue)
			_ = st.Audit(context.Background(), principalID, "provider.scrobble", target, string(detail))
		}(rep, id, playedMs, totalMs, principalID, target, roomID)
	}

	// prewarmLyrics 异步触发歌词预热；绝不阻塞房间 actor 循环或就绪门控。
	prewarmLyrics := func(entry QueueEntry) {
		p := r.lyricsPrewarmer()
		if p == nil || entry.TrackRef == "" || ctx.Err() != nil {
			return
		}
		tr := provider.Track{
			Ref:          provider.TrackRef(entry.TrackRef),
			Title:        entry.Title,
			Artist:       entry.Artist,
			Album:        entry.Album,
			DurationMs:   entry.DurationMs,
			CoverURL:     entry.CoverURL,
			SourceURL:    entry.SourceURL,
			Contributors: entry.Contributors,
		}
		go func() {
			pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			p.Prewarm(pctx, tr)
		}()
	}

	// startPlayback 只在音频就绪后建立时间线，提前量从此刻开始计算。
	startPlayback := func(next QueueEntry) {
		startPending = nil
		cancelStart()
		if row, err := r.st.GetCacheRow(ctx, next.TrackRef); err == nil {
			next.SizeBytes = row.SizeBytes
			next.BitrateKbps = row.BitrateKbps
		}
		playback = &Playback{
			Current: &next, PositionMs: -effectiveLeadMs(), UpdatedAt: nowMs(), Playing: true, Rate: 1.0,
		}
		scheduleEnd()
		broadcast(InterestPlayback, playbackMsg)
		if len(queue) > 0 {
			if r.cache != nil {
				go r.cache.Prefetch(provider.TrackRef(queue[0].TrackRef))
			}
			prewarmLyrics(queue[0])
		}
		if radio != nil && len(queue) < 3 {
			refill(false, "")
		}
	}

	startTrack := func(next QueueEntry) {
		prewarmLyrics(next)
		ref := provider.TrackRef(next.TrackRef)
		if r.cache == nil || r.cache.Lookup(ctx, ref) != "" {
			startPlayback(next)
			return
		}
		startPending = &next
		startGeneration++
		generation := startGeneration
		waitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		startCancel = cancel
		go func() {
			defer cancel()
			err := r.cache.WaitReady(waitCtx, ref)
			select {
			case r.inbound <- action{
				kind: actStartReady, generation: generation, entryID: next.EntryID, ref: next.TrackRef, err: err,
			}:
			case <-ctx.Done():
			}
		}()
	}

	// advance 切到队首（或进入空闲）；电台模式下队列见底自动补充。
	// 毒化条目（时长未知，如元数据缺失的历史遗留）直接丢弃——
	// 它们会让 scheduleEnd 永不触发，队列永久停滞。
	//
	// 新曲目的 position 起于 -startLeadMs：房间时间线在曲间留出一段提前量，
	// 客户端用它装载解码，到 position 0 时同时开声。没有这段窗口时，
	// 客户端装载完成时房间已经走过几百毫秒，只能 seek 过去——头部固定丢失。
	advanceReady := func(reason string) error {

		now := nowMs()
		if len(queue) == 0 {
			// 先清掉游标再记历史：落库失败时房间状态保持不变。
			if err := persistQueue(nil, nil); err != nil {
				return err
			}
			finishCurrent(reason, now)
			cancelStart()
			startPending = nil
			timerSeq++
			playback = &Playback{Rate: 1.0}
			if timer != nil {
				timer.Stop()
				timer = nil
			}
			broadcast(InterestPlayback, playbackMsg)
			return nil
		}

		removeCount := 0
		var next QueueEntry
		hasNext := false
		for removeCount < len(queue) && removeCount < 100 {
			candidate := queue[removeCount]
			removeCount++
			if candidate.DurationMs > 0 {
				next = candidate
				hasNext = true
				break
			}
		}
		removed := append([]QueueEntry(nil), queue[:removeCount]...)
		remaining := append([]QueueEntry(nil), queue[removeCount:]...)
		var nextCurrent *QueueEntry
		if hasNext {
			nextCurrent = &next
		}
		if err := commitQueueWithCurrent(nextCurrent, remaining, queueRemoveOps(removed)); err != nil {
			return err
		}

		finishCurrent(reason, now)
		cancelStart()
		startPending = nil
		playback = &Playback{Rate: 1.0}
		timerSeq++
		if timer != nil {
			timer.Stop()
			timer = nil
		}
		for _, entry := range removed {
			if entry.DurationMs <= 0 {
				log.Printf("room %s: dropping entry %s (%s): zero/unknown duration", r.ID, entry.EntryID, entry.TrackRef)
			}
		}
		if !hasNext {
			// 每次最多丢弃 100 条，防止病态电台源持续产出无时长条目。
			playback = &Playback{Rate: 1.0}
			if timer != nil {
				timer.Stop()
				timer = nil
			}
			broadcast(InterestPlayback, playbackMsg)
			return nil
		}

		startTrack(next)
		return nil
	}

	advance := func(reason string) error {
		cancelStart()
		if refillPendingStart {
			return nil
		}
		if len(queue) == 0 && radio != nil {
			refill(true, reason)
			return nil
		}
		return advanceReady(reason)
	}

	completePendingStart := func() {
		if !refillPendingStart {
			return
		}
		reason := refillPendingReason
		refillPendingStart = false
		refillPendingReason = ""
		if err := advanceReady(reason); err != nil {
			log.Printf("room %s: complete radio advance: %v", r.ID, err)
		}
	}

	// 启动即恢复：重启后播放状态丢失，但当前曲目留在队列里（由 current_entry_id
	// 标记），所以可以从它本身续播，而不是像以前那样跳过它从下一首开始。
	// 时长未知的条目会让 scheduleEnd 永不触发，交给 advance 按毒化条目丢弃。
	switch {
	case resumed != nil && resumed.DurationMs > 0:
		startTrack(*resumed)
	case resumed != nil || len(queue) > 0:
		if err := advance("resume-after-restart"); err != nil {
			log.Printf("room %s: resume queue: %v", r.ID, err)
		}
	}

	entryByID := func(entryID string) (QueueEntry, bool) {
		if playback != nil && playback.Current != nil && playback.Current.EntryID == entryID {
			return *playback.Current, true
		}
		if startPending != nil && startPending.EntryID == entryID {
			return *startPending, true
		}
		for _, entry := range queue {
			if entry.EntryID == entryID {
				return entry, true
			}
		}
		return QueueEntry{}, false
	}

	for {
		select {
		case <-ctx.Done():
			return
		case result := <-sourceResults:
			if ctx.Err() != nil {
				return
			}
			sourceInFlight = false
			request := result.request
			active := desiredSourceID == request.id && desiredSourceSpec == request.spec
			switch {
			case !active:
				request.reply <- context.Canceled
			case result.err != nil:
				if radio == nil {
					desiredSourceID = 0
					desiredSourceSpec = ""
				} else {
					desiredSourceID = radio.id
					desiredSourceSpec = radio.spec
				}
				request.reply <- result.err
			default:
				radio = &radioState{
					id: request.id, src: result.src, spec: request.spec,
					description: result.src.Description(), finite: result.src.Finite(),
					shuffle: request.shuffle, once: request.once,
				}
				broadcast(InterestRadio, func(ClientConn) any { return radioMsg() })
				if startPending == nil && (playback == nil || playback.Current == nil) {
					refill(true, "")
				} else if len(queue) < 3 {
					refill(false, "")
				}
				request.reply <- nil
			}
			if queuedSource != nil {
				request := *queuedSource
				queuedSource = nil
				startSourceConstruction(request)
			}

		case result := <-refillResults:
			if ctx.Err() != nil {
				return
			}
			refillInFlight = false
			if radio == nil || radio.id != result.radioID {
				if radio == nil {
					refillPendingStart = false
					refillPendingReason = ""
				} else if refillPendingStart || len(queue) < 3 {
					refill(refillPendingStart, refillPendingReason)
				}
				break
			}
			if result.err != nil {
				log.Printf("[room %s] radio %s: %v (stopping)", r.ID, result.spec, result.err)
				stopRadio()
				completePendingStart()
				break
			}
			tracks := result.tracks
			exhausted := result.exhausted
			if len(tracks) > result.limit {
				tracks = tracks[:result.limit]
				exhausted = false
			}
			if policy.MaxQueue > 0 {
				capacity := max(0, policy.MaxQueue-len(queue))
				if len(tracks) > capacity {
					tracks = tracks[:capacity]
				}
			}
			if len(tracks) > 0 {
				entries := make([]QueueEntry, len(tracks))
				for i, track := range tracks {
					entries[i] = EntryFromTrack(track, "radio")
				}
				start := len(queue)
				next := make([]QueueEntry, start+len(entries))
				copy(next, queue)
				copy(next[start:], entries)
				if err := commitQueue(next, queueAddOps(entries, start)); err != nil {
					log.Printf("room %s: persist radio refill: %v (stopping)", r.ID, err)
					stopRadio()
					completePendingStart()
					break
				}
			}
			if exhausted {
				stopRadio()
			}
			completePendingStart()

		case a := <-r.inbound:
			now := nowMs()
			switch a.kind {
			case actJoin:
				clients[a.client.ID()] = a.client
				// 按连接声明的 interest 推入房快照。
				// Headless Player 通常只订 InterestPlayback（含专属 stream ticket）。
				interest := a.client.Interests()
				if interest.Has(InterestPlayback) {
					a.client.Send(playbackMsg(a.client))
				}
				if interest.Has(InterestQueue) {
					if err := sendQueueSnapshot(a.client); err != nil {
						log.Printf("room %s: queue snapshot for %s: %v", r.ID, a.client.ID(), err)
						a.client.Send(map[string]any{
							"type": "error",
							"data": map[string]any{"code": "queue_snapshot_failed", "message": err.Error()},
						})
					}
				}
				if interest.Has(InterestRadio) {
					a.client.Send(radioMsg())
				}
				if interest.Has(InterestListeners) {
					broadcast(InterestListeners, func(ClientConn) any { return listenersMsg() })
				}

			case actQueueSync:
				if _, joined := clients[a.client.ID()]; !joined || !a.client.Interests().Has(InterestQueue) {
					a.result <- ErrForbidden
					break
				}
				a.result <- sendQueueSnapshot(a.client)

			case actLeave:
				wasListener := a.client.Interests().Has(InterestListeners)
				delete(clients, a.client.ID())
				delete(loadSamples, a.client.ID())
				if wasListener {
					broadcast(InterestListeners, func(ClientConn) any { return listenersMsg() })
				}

			case actPlayerMetrics:
				if _, joined := clients[a.clientID]; !joined || a.metrics.LoadMs < 0 {
					break
				}
				sample, ok := loadSamples[a.clientID]
				loadMs := float64(a.metrics.LoadMs)
				if ok && time.Since(sample.at) <= 10*time.Minute {
					loadMs = (sample.emaMs + loadMs) / 2
				}
				loadSamples[a.clientID] = playerLoadSample{emaMs: loadMs, at: time.Now()}

			case actAdd:
				entries := a.entries
				if len(entries) == 0 {
					entries = []QueueEntry{a.entry}
				}
				n := len(entries)
				// 原子预校验：上限按批量后投影值计算，任一不通过一条不加
				if policy.MaxQueue > 0 && len(queue)+n > policy.MaxQueue {
					a.result <- ErrQueueFull
					break
				}
				if lim := policy.queueLimit(a.actor); lim > 0 {
					pending := 0
					for _, e := range queue {
						if e.RequestedBy == a.actor.ID {
							pending++
						}
					}
					if pending+n > lim {
						a.result <- ErrQuotaExceeded
						break
					}
				}
				wasEmpty := len(queue) == 0
				firstAdded := len(queue)
				next := make([]QueueEntry, firstAdded+n)
				copy(next, queue)
				for i, entry := range entries {
					entry = cloneEntry(entry)
					entry.RequesterName = a.actor.Name
					next[firstAdded+i] = entry
				}
				added := next[firstAdded:]
				if err := commitQueue(next, queueAddOps(added, firstAdded)); err != nil {
					a.result <- err
					break
				}
				if startPending == nil && (playback == nil || playback.Current == nil) {
					// 自动开播是独立的内部队列变化；失败时保留已成功提交的点歌。
					if err := advance(""); err != nil {
						log.Printf("room %s: auto-advance after add: %v", r.ID, err)
					}
				} else if wasEmpty && len(queue) > 0 {
					// 追加前队列为空：新条目即队首候补，预热音频缓存与歌词。
					if r.cache != nil {
						go r.cache.Prefetch(provider.TrackRef(queue[0].TrackRef))
					}
					prewarmLyrics(queue[0])
				}
				a.result <- nil

			case actRemove:
				idx := -1
				for i, e := range queue {
					if e.EntryID == a.entryID {
						idx = i
						break
					}
				}
				if idx < 0 {
					a.result <- ErrEntryNotFound
					break
				}
				if !a.removeAny && queue[idx].RequestedBy != a.actor.ID {
					a.result <- ErrForbidden
					break
				}
				removed := queue[idx]
				next := make([]QueueEntry, 0, len(queue)-1)
				next = append(next, queue[:idx]...)
				next = append(next, queue[idx+1:]...)
				err := commitQueue(next, []QueuePatchOp{{Op: QueueOpRemove, EntryID: removed.EntryID}})
				a.result <- err

			case actMove:
				if a.toIndex < 0 || a.toIndex >= len(queue) {
					a.result <- ErrInvalidQueueIndex
					break
				}
				idx := -1
				for i, entry := range queue {
					if entry.EntryID == a.entryID {
						idx = i
						break
					}
				}
				if idx < 0 {
					a.result <- ErrEntryNotFound
					break
				}
				moved := queue[idx]
				without := make([]QueueEntry, 0, len(queue)-1)
				without = append(without, queue[:idx]...)
				without = append(without, queue[idx+1:]...)
				next := make([]QueueEntry, 0, len(queue))
				next = append(next, without[:a.toIndex]...)
				next = append(next, moved)
				next = append(next, without[a.toIndex:]...)
				err := commitQueue(next, []QueuePatchOp{{
					Op: QueueOpMove, EntryID: moved.EntryID, ToIndex: a.toIndex,
				}})
				a.result <- err

			case actClear:
				err := commitQueue([]QueueEntry{}, []QueuePatchOp{{Op: QueueOpClear}})
				a.result <- err

			case actPause:
				if startPending != nil || playback == nil || playback.Current == nil || !playback.Playing {
					a.result <- ErrNoPlayback
					break
				}
				playback.PositionMs = position(playback, now)
				playback.Playing = false
				playback.UpdatedAt = now
				if timer != nil {
					timer.Stop()
					timer = nil
				}
				broadcast(InterestPlayback, playbackMsg)
				a.result <- nil

			case actResume:
				if startPending != nil || playback == nil || playback.Current == nil || playback.Playing {
					a.result <- ErrNoPlayback
					break
				}
				playback.Playing = true
				playback.UpdatedAt = now
				scheduleEnd()
				broadcast(InterestPlayback, playbackMsg)
				a.result <- nil

			case actSeek:
				if startPending != nil || playback == nil || playback.Current == nil {
					a.result <- ErrNoPlayback
					break
				}
				p := a.posMs
				if p < 0 {
					p = 0
				}
				if d := playback.Current.DurationMs; d > 0 && p > d {
					p = d
				}
				playback.PositionMs = p
				playback.UpdatedAt = now
				scheduleEnd()
				broadcast(InterestPlayback, playbackMsg)
				a.result <- nil

			case actSkip:
				a.result <- advance("skipped")

			case actTimerEnd:
				if startPending != nil || a.timerID != timerSeq {
					break // 等待就绪或过期 timer，忽略
				}
				if err := advance("finished"); err != nil {
					log.Printf("room %s: timer advance: %v", r.ID, err)
				}

			case actStartReady:
				if startPending == nil || a.generation != startGeneration ||
					a.entryID != startPending.EntryID || a.ref != startPending.TrackRef {
					break
				}
				if a.err != nil {
					log.Printf("room %s: current %s unplayable: %v", r.ID, a.ref, a.err)
					if err := advance("unplayable"); err != nil {
						log.Printf("room %s: unplayable advance: %v", r.ID, err)
					}
				} else {
					startPlayback(*startPending)
				}

			case actRadioPlay:
				sourceSeq++
				request := radioSourceRequest{
					id: sourceSeq, spec: a.source, shuffle: a.shuffle, once: a.once,
					reply: a.result,
				}
				desiredSourceID = request.id
				desiredSourceSpec = request.spec
				if sourceInFlight {
					if queuedSource != nil {
						queuedSource.reply <- context.Canceled
					}
					queuedSource = &request
				} else {
					startSourceConstruction(request)
				}

			case actRadioStop:
				desiredSourceID = 0
				desiredSourceSpec = ""
				if queuedSource != nil {
					queuedSource.reply <- context.Canceled
					queuedSource = nil
				}
				stopRadio()
				completePendingStart()
				a.result <- nil

			case actDirectorySnapshot:
				listenerCount := 0
				for _, c := range clients {
					if c.Interests().Has(InterestListeners) {
						listenerCount++
					}
				}
				snapshot := DirectorySnapshot{ListenerCount: listenerCount}
				if playback != nil && playback.Current != nil {
					cur := playback.Current
					coverURL := cur.CoverURL
					if coverURL != "" {
						coverURL = "/api/v1/cover/" + url.PathEscape(cur.TrackRef)
					}
					snapshot.NowPlaying = &NowPlayingSummary{
						Title: cur.Title, Artist: cur.Artist, DurationMs: cur.DurationMs,
						CoverURL: coverURL, PositionMs: playback.PositionMs,
						UpdatedAt: playback.UpdatedAt, Playing: playback.Playing, Rate: playback.Rate,
					}
				}
				a.snapshot <- snapshot

			case actSnapshot:
				a.stateSnapshot <- snapshotFor(a.actor, a.includeStreamURL)

			case actEntryTicket:
				entry, ok := entryByID(a.entryID)
				if !ok {
					a.ticket <- entryTicketResult{err: ErrEntryNotFound}
					break
				}
				if entry.RequestedBy != a.actor.ID {
					a.ticket <- entryTicketResult{err: ErrForbidden}
					break
				}
				issued := r.authm.IssueTicket(a.actor.ID, entry.TrackRef)
				a.ticket <- entryTicketResult{ticket: EntryTicket{
					EntryID: entry.EntryID, TrackRef: entry.TrackRef,
					DurationMs: entry.DurationMs,
					StreamURL:  streamURL(issued.Token, entry.TrackRef),
					ExpiresAt:  issued.ExpiresAt,
				}}

			case actSetPolicy:
				p, err := ParsePolicy(a.policyRaw)
				if err != nil {
					a.result <- err
					break
				}
				if err := r.st.UpdateRoomPolicy(ctx, r.ID, a.policyRaw); err != nil {
					a.result <- err
					break
				}
				policy = p
				r.policyRaw = a.policyRaw
				a.result <- nil

			case actLyricsChanged:
				if playback != nil && playback.Current != nil && playback.Current.TrackRef == a.ref {
					broadcast(InterestPlayback, func(ClientConn) any {
						return map[string]any{
							"type": "lyrics.changed",
							"data": map[string]any{
								"track_ref":  a.ref,
								"updated_at": a.updatedAt,
							},
						}
					})
				}
			}
		}
	}
}

// streamURL 为当前观察者签发绑定身份与曲目的短期票据。
func (r *Room) streamURL(id auth.Identity, trackRef string) string {
	issued := r.authm.IssueTicket(id.ID, trackRef)
	return streamURL(issued.Token, trackRef)
}

func streamURL(token, trackRef string) string {
	return "/stream/v1/" + url.PathEscape(trackRef) + "?ticket=" + token
}

// loadQueue 读取持久队列，并按 current_entry_id 把当前曲目从待播队列中切分出来。
// 返回的队列与线上表示一致：只含待播条目。
func (r *Room) loadQueue() ([]QueueEntry, *QueueEntry) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, currentEntryID, err := r.st.LoadQueue(ctx, r.ID)
	if err != nil {
		return nil, nil
	}
	out := make([]QueueEntry, len(rows))
	for i, row := range rows {
		var contributors []provider.Contributor
		if row.ContributorsJSON != "" {
			json.Unmarshal([]byte(row.ContributorsJSON), &contributors)
		}
		out[i] = QueueEntry{
			EntryID: row.EntryID, TrackRef: row.TrackRef, Title: row.Title,
			Artist: row.Artist, DurationMs: row.DurationMs,
			Album: row.Album, CoverURL: row.CoverURL, SourceURL: row.SourceURL,
			Contributors: contributors,
			RequestedBy:  row.RequestedBy, AddedAt: row.AddedAt,
			RequesterName: row.RequesterName,
		}
	}
	if currentEntryID == "" {
		return out, nil
	}
	for i := range out {
		if out[i].EntryID != currentEntryID {
			continue
		}
		current := out[i]
		return append([]QueueEntry(nil), out[i+1:]...), &current
	}
	// 游标指向的条目已不在队列里（异常漂移）：整队按待播处理，宁可重播一首也不丢队列。
	return out, nil
}

// NewEntryID 生成队列条目 ID。
func NewEntryID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return "e_" + hex.EncodeToString(b)
}
