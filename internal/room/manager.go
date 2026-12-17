package room

import (
	"context"
	"errors"
	"sync"

	"github.com/youwenqwq/yuzu-jukebox/internal/auth"
	"github.com/youwenqwq/yuzu-jukebox/internal/cache"
	"github.com/youwenqwq/yuzu-jukebox/internal/provider"
	"github.com/youwenqwq/yuzu-jukebox/internal/store"
)

var ErrRoomNotFound = errors.New("room not found")

// Manager 持有所有房间 actor。房间在启动时从 DB 加载，
// 生命周期与进程一致（持久房间模型）。
type Manager struct {
	st      *store.Store
	authm   *auth.Manager
	cache   *cache.Cache
	reg     *provider.Registry
	codeKey []byte

	ctx             context.Context // actor 生命周期绑定进程，而非任何请求
	mu              sync.RWMutex
	rooms           map[string]*Room
	cancels         map[string]context.CancelFunc
	lyricsPrewarmer LyricsPrewarmer
}

func NewManager(ctx context.Context, st *store.Store, authm *auth.Manager, c *cache.Cache, reg *provider.Registry, codeKey []byte) *Manager {
	return &Manager{
		ctx: ctx, st: st, authm: authm, cache: c, reg: reg, codeKey: codeKey,
		rooms: map[string]*Room{}, cancels: map[string]context.CancelFunc{},
	}
}

// SetLyricsPrewarmer 配置异步歌词预热器，并同步应用到所有已启动与后续新建的房间。
func (m *Manager) SetLyricsPrewarmer(p LyricsPrewarmer) {
	m.mu.Lock()
	m.lyricsPrewarmer = p
	rooms := make([]*Room, 0, len(m.rooms))
	for _, r := range m.rooms {
		rooms = append(rooms, r)
	}
	m.mu.Unlock()
	for _, r := range rooms {
		r.SetLyricsPrewarmer(p)
	}
}

// BroadcastLyricsChanged 向所有正在播放 trackRef 的房间广播 lyrics.changed。
func (m *Manager) BroadcastLyricsChanged(trackRef string, updatedAt int64) {
	if trackRef == "" {
		return
	}
	for _, r := range m.List() {
		r.BroadcastLyricsChanged(trackRef, updatedAt)
	}
}

func (m *Manager) ValidateAccessConfig(config AccessConfig) error {
	return ValidateAccessConfig(config, len(m.codeKey) > 0)
}

// Load 从 DB 加载全部房间并启动 actor。
func (m *Manager) Load() error {
	rows, err := m.st.ListRooms(m.ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		m.spawn(row)
	}
	return nil
}

// Spawn 新建房间（REST 管理接口调用）。
func (m *Manager) Spawn(row store.Room) *Room {
	return m.spawn(row)
}

func (m *Manager) spawn(row store.Room) *Room {
	r := newPersistentRoom(row, m.codeKey, m.st, m.authm, m.cache, m.reg)
	rctx, cancel := context.WithCancel(m.ctx)
	m.mu.Lock()
	if m.lyricsPrewarmer != nil {
		r.SetLyricsPrewarmer(m.lyricsPrewarmer)
	}
	m.rooms[row.ID] = r
	m.cancels[row.ID] = cancel
	m.mu.Unlock()
	go r.Run(rctx)
	return r
}

// Delete 停止并移除房间 actor（DB 清理由调用方负责）。
func (m *Manager) Delete(id string) {
	m.mu.Lock()
	cancel, ok := m.cancels[id]
	if ok {
		delete(m.cancels, id)
	}
	delete(m.rooms, id)
	m.mu.Unlock()
	if ok {
		cancel()
	}
}

func (m *Manager) Get(id string) (*Room, error) {
	m.mu.RLock()
	r, ok := m.rooms[id]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrRoomNotFound
	}
	return r, nil
}

// DirectoryRoom 是 manager 汇总后的大厅目录条目。
type DirectoryRoom struct {
	ID                string
	Name              string
	PolicyRaw         string
	AccessMode        AccessMode
	CodePeriodSeconds int64
	TrustedRoles      []string
	ListenerCount     int
	NowPlaying        *NowPlayingSummary
}

// Directory 汇总各房间 actor 的实时非敏感摘要。
func (m *Manager) Directory() []DirectoryRoom {
	rooms := m.List()
	out := make([]DirectoryRoom, 0, len(rooms))
	for _, r := range rooms {
		snapshot, err := r.DirectorySnapshot()
		if err != nil {
			continue
		}
		access := r.AccessConfig()
		out = append(out, DirectoryRoom{
			ID: r.ID, Name: r.Name, PolicyRaw: r.PolicyRaw(),
			AccessMode: access.Mode, CodePeriodSeconds: access.CodePeriodSeconds,
			TrustedRoles:  access.TrustedRoles,
			ListenerCount: snapshot.ListenerCount, NowPlaying: snapshot.NowPlaying,
		})
	}
	return out
}

func (m *Manager) List() []*Room {
	m.mu.RLock()
	out := make([]*Room, 0, len(m.rooms))
	for _, r := range m.rooms {
		out = append(out, r)
	}
	m.mu.RUnlock()
	return out
}
