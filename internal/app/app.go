// Package app 组装全部依赖，产出可运行的 http.Handler。
// main 与集成测试共用这一入口。
package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/youwenqwq/yuzu-jukebox/internal/auth"
	"github.com/youwenqwq/yuzu-jukebox/internal/cache"
	"github.com/youwenqwq/yuzu-jukebox/internal/config"
	"github.com/youwenqwq/yuzu-jukebox/internal/control"
	"github.com/youwenqwq/yuzu-jukebox/internal/coverurl"
	"github.com/youwenqwq/yuzu-jukebox/internal/credmon"
	"github.com/youwenqwq/yuzu-jukebox/internal/httpapi"
	"github.com/youwenqwq/yuzu-jukebox/internal/lyrics"
	"github.com/youwenqwq/yuzu-jukebox/internal/plsync"
	"github.com/youwenqwq/yuzu-jukebox/internal/provider"
	"github.com/youwenqwq/yuzu-jukebox/internal/provider/bili"
	"github.com/youwenqwq/yuzu-jukebox/internal/provider/local"
	"github.com/youwenqwq/yuzu-jukebox/internal/provider/ncm"
	"github.com/youwenqwq/yuzu-jukebox/internal/provider/qq"
	"github.com/youwenqwq/yuzu-jukebox/internal/room"
	"github.com/youwenqwq/yuzu-jukebox/internal/store"
	"github.com/youwenqwq/yuzu-jukebox/internal/webui"
	"github.com/youwenqwq/yuzu-jukebox/internal/wsapi"
)

type App struct {
	Handler http.Handler
	Store   *store.Store
	Control *control.Service
}

func New(ctx context.Context, cfg config.Config) (*App, error) {

	for _, dir := range []string{cfg.MediaDir, cfg.CacheDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}

	key, err := cfg.SecretKeyBytes()
	if err != nil {
		return nil, fmt.Errorf("secret_key: %w", err)
	}
	coverSigner := coverurl.New(key)
	st, err := store.Open(cfg.DBPath, key)
	if err != nil {
		return nil, err
	}
	integrations := auth.NewIntegrationRegistry(st)
	bindings := auth.NewBindingService(st)
	playerAuth := auth.NewPlayerRegistry(st)

	authm := auth.NewManager(cfg.AdminPassword, st, auth.WithSessionTTL(cfg.SessionTTL()))
	go runSessionJanitor(ctx, authm, st)
	reg := provider.NewRegistry()
	lp := local.New(cfg.MediaDir, st)
	reg.Register(lp)
	if cfg.NCM.Enabled {
		reg.Register(ncm.New(cfg.NCM.BaseURL, cfg.NCM.Level, st))
	}
	if cfg.Bili.Enabled {
		reg.Register(bili.New(cfg.Bili.BaseURL, st))
	}
	if cfg.QQ.Enabled {
		reg.Register(qq.New(cfg.QQ.BaseURL, cfg.QQ.FileType, st))
	}

	c := cache.New(cfg.CacheDir, cfg.CacheMaxBytes, cfg.Cache.MaxObjectBytes, st, reg)
	lyricsSvc := lyrics.NewService(st, reg)

	rooms := room.NewManager(ctx, st, authm, c, reg, key)
	rooms.SetLyricsPrewarmer(lyricsSvc)
	if err := rooms.Load(); err != nil {
		return nil, err
	}

	controls := control.NewService(rooms, reg, control.NewAuthorizer(st))

	mon := credmon.New(reg, st)
	go mon.Run(ctx)
	if cfg.PlaylistSyncIntervalMinutes > 0 {
		syncer := plsync.New(reg, st, coverSigner)
		syncer.SetInterval(time.Duration(cfg.PlaylistSyncIntervalMinutes) * time.Minute)
		go syncer.Run(ctx)
	}

	var oidcValidator *auth.OIDCValidator
	if cfg.OIDC.Enabled && cfg.OIDC.Issuer != "" {
		oidcValidator = auth.NewOIDCValidator(cfg.OIDC.Issuer, cfg.OIDC.ClientID, cfg.OIDC.ExtraClientIDs...)
		log.Printf("oidc: issuer %s (client_id %s, extras %v)", cfg.OIDC.Issuer, cfg.OIDC.ClientID, cfg.OIDC.ExtraClientIDs)
	}

	ws := wsapi.NewServer(authm, playerAuth, controls, st)
	api := httpapi.NewServer(st, authm, integrations, bindings, rooms, reg, lp, c, controls, ws, oidcValidator, cfg.OIDC.RoleMapping, cfg.NCM.CoverDirect, cfg.Media.MaxUploadBytes)
	api.SetLyricsService(lyricsSvc)
	api.SetCoverSecret(key)
	api.SetPlaylistCoverDir(filepath.Join(cfg.MediaDir, "playlist_covers"))

	if cfg.CacheAutoPruneDays > 0 {
		go runCacheJanitor(ctx, c, cfg.CacheAutoPruneDays)
	}

	// WebUI 同源托管：CORS 只包后端，静态资源无需跨域头；
	// API/流/WS 前缀在 webui 内部直接放行到后端。
	apiHandler := httpapi.CORSMiddleware(cfg.CORS, api.Handler())
	return &App{
		Handler: webui.Wrap(apiHandler, cfg.Web, cfg.AdminPassword != ""),
		Store:   st,
		Control: controls,
	}, nil
}

func runSessionJanitor(ctx context.Context, manager *auth.Manager, st *store.Store) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if err := manager.PruneExpired(ctx, now); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("[auth] session prune failed: %v", err)
			}
			if err := st.PruneIdempotency(ctx, now.UnixMilli()); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("[http] idempotency prune failed: %v", err)
			}
			if err := st.PruneExternalBindingCodes(ctx, now.UnixMilli()); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("[auth] binding code prune failed: %v", err)
			}
		}
	}
}

func runCacheJanitor(ctx context.Context, c *cache.Cache, unusedDays int) {
	initial := time.NewTimer(time.Minute)
	defer initial.Stop()
	select {
	case <-ctx.Done():
		return
	case <-initial.C:
	}

	prune := func() {
		evicted, freed, err := c.PruneUnused(ctx, time.Duration(unusedDays)*24*time.Hour)
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				log.Printf("[cache] auto prune failed: %v", err)
			}
			return
		}
		log.Printf("[cache] auto prune: evicted %d entries, freed %d bytes", evicted, freed)
	}
	prune()

	ticker := time.NewTicker(6 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			prune()
		}
	}
}
