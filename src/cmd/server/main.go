// Kisbook server — Odoo-shaped startup:
//
//	go run ./cmd/server -c console.conf -d kisbook_backend
//
// The -d database is created at boot if missing (Odoo init process),
// then the HTTP server listens on http_port (default 8070).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"sort"
	"syscall"
	"time"

	_ "kisbook/addons/simple_task" // registers its module factory via init()
	"kisbook/internal/addons/base"
	"kisbook/internal/addons/web"
	"kisbook/internal/assets"
	"kisbook/internal/config"
	"kisbook/internal/orm"
	"kisbook/internal/session"
	"kisbook/internal/store"
	"kisbook/internal/webroutes"

	"github.com/redis/go-redis/v9"
)

// loggingWriter captures status/byte counts for request logging.
type loggingWriter struct {
	http.ResponseWriter
	status      int
	bytes       int
	wroteHeader bool
}

func (w *loggingWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *loggingWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	return n, err
}

// loggingHandler logs every request (method, path, status, bytes,
// duration; DEBUG normally, WARN/ERROR for failures) and recovers
// handler panics into a logged 500 JSON-RPC error instead of a dropped
// connection (which the OWL client surfaces as "Connection lost").
func loggingHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		lw := &loggingWriter{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("panic recovered", "method", r.Method, "path", r.URL.Path,
					"panic", fmt.Sprint(rec), "stack", string(debug.Stack()))
				if !lw.wroteHeader {
					lw.WriteHeader(http.StatusInternalServerError)
					_ = json.NewEncoder(lw).Encode(map[string]any{
						"jsonrpc": "2.0", "id": nil,
						"error": map[string]any{"code": 0, "message": "Odoo Server Error",
							"data": map[string]any{"name": "builtins.PanicError", "message": fmt.Sprint(rec)}},
					})
				}
			}
			level := slog.LevelDebug
			if lw.status >= 500 {
				level = slog.LevelError
			} else if lw.status >= 400 {
				level = slog.LevelWarn
			}
			slog.Log(r.Context(), level, "request", "method", r.Method, "path", r.URL.Path,
				"status", lw.status, "bytes", lw.bytes, "duration", time.Since(start).String())
		}()
		next.ServeHTTP(lw, r)
	})
}

// loadManifestData loads each loaded module's manifest Data+Demo files
// (in dependency order, listed order) through the generic data loader.
// Demo files load every boot for now (F2 preserves prior behavior;
// demo gating is an open decision in docs/FRAMEWORK_PLAN.md). Files are
// read from the addon's on-disk directory recorded at discovery.
func loadManifestData(env *orm.Env, loaded []string, byName map[string]orm.Manifest) error {
	for _, name := range loaded {
		man, ok := byName[name]
		if !ok {
			continue
		}
		files := append(append([]string{}, man.Data...), man.Demo...)
		for _, rel := range files {
			path := filepath.Join(man.Dir, rel)
			content, err := os.ReadFile(path)
			if err != nil {
				return fmt.Errorf("read data file %s (module %s): %w", path, name, err)
			}
			if err := orm.LoadDataFile(env, name, rel, content); err != nil {
				return fmt.Errorf("load data file %s (module %s): %w", path, name, err)
			}
			slog.Info("loaded data file", "module", name, "file", rel)
		}
	}
	return env.Flush()
}

func logLevel(s string) slog.Level {
	switch s {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func run() error {
	cfg, err := config.Load(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "kisbook:", err)
		fmt.Fprintln(os.Stderr, "usage: kisbook -c console.conf -d <dbname> [-p http_port]")
		os.Exit(2)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: logLevel(cfg.LogLevel)}))
	slog.SetDefault(logger)
	for _, w := range cfg.Warnings {
		slog.Warn(w)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Mirror Odoo init: ensure the -d database exists, then init schema.
	if err := store.EnsureDatabase(ctx, cfg); err != nil {
		return err
	}
	pool, err := store.InitSchema(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()

	discovered, manifests, err := orm.DiscoverModulesFromRoots(
		[]string{"./addons", "./internal/addons"})
	if err != nil {
		return fmt.Errorf("discover modules: %w", err)
	}
	manifestsByName := map[string]orm.Manifest{}
	for _, manifest := range manifests {
		manifestsByName[manifest.Name] = manifest
		slog.Info("discovered addon", "name", manifest.Name,
			"depends", manifest.Depends, "modules", manifest.Modules,
			"data", manifest.Data, "demo", manifest.Demo)
	}
	// Install every discovered module (factories are compiled in; the
	// directory scan decides the set — F2 removed the hardcoded list).
	install := make([]string, 0, len(discovered))
	for name := range discovered {
		install = append(install, name)
	}
	sort.Strings(install)
	reg, err := orm.LoadRegistry(discovered, install)
	if err != nil {
		return fmt.Errorf("load registry: %w", err)
	}
	pgStore := store.NewPGStore(pool)
	newEnv := func() *orm.Env { return orm.NewEnvironmentWithStore(reg, pgStore) }
	if err := webroutes.SeedAdmin(newEnv()); err != nil {
		return err
	}
	if err := webroutes.SeedMetadata(newEnv(), reg.Loaded); err != nil {
		return err
	}
	if err := loadManifestData(newEnv(), reg.Loaded, manifestsByName); err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":   "ok",
			"database": cfg.DBName,
			"port":     cfg.HTTPPort,
		})
	})

	// Sessions live in Redis (survive server restarts); fail fast if
	// Redis is unreachable rather than silently losing sessions.
	rdb := redis.NewClient(&redis.Options{
		Addr:     fmt.Sprintf("%s:%d", cfg.RedisHost, cfg.RedisPort),
		Password: cfg.RedisPassword,
		DB:       0,
	})
	defer rdb.Close()
	pingCtx, pingCancel := context.WithTimeout(ctx, 5*time.Second)
	pingErr := rdb.Ping(pingCtx).Err()
	pingCancel()
	if pingErr != nil {
		return fmt.Errorf("redis session store unreachable at %s:%d: %w", cfg.RedisHost, cfg.RedisPort, pingErr)
	}
	sessions := session.NewRedisStore(rdb, session.DefaultTTL)

	webSrv, err := webroutes.New(cfg, reg, sessions, newEnv)
	if err != nil {
		return err
	}
	webStaticFS, err := fs.Sub(web.Static, "static")
	if err != nil {
		return err
	}
	baseStaticFS, err := fs.Sub(base.Static, "static")
	if err != nil {
		return err
	}
	// Embedded-only provider (F7.2): CSS bundles are prebuilt by
	// cmd/genassets and embedded; the server never invokes a SCSS
	// compiler (or Python) at runtime.
	assetProvider, err := assets.NewProvider(webStaticFS, baseStaticFS)
	if err != nil {
		return err
	}
	webSrv.Assets = assetProvider
	for _, bundle := range []struct{ name, kind string }{
		{"web.assets_web", "js"}, {"web.assets_web", "css"},
		{"web.assets_web_print", "css"}, {"web.assets_backend", "js"},
	} {
		start := time.Now()
		var size int
		if bundle.kind == "js" {
			content, err := assetProvider.BundleJS(bundle.name)
			if err != nil {
				return fmt.Errorf("generate bundle %s.js: %w", bundle.name, err)
			}
			size = len(content)
		} else {
			content, err := assetProvider.BundleCSS(bundle.name)
			if err != nil {
				return fmt.Errorf("generate bundle %s.css: %w", bundle.name, err)
			}
			size = len(content)
		}
		slog.Info("asset bundle generated", "bundle", bundle.name+"."+bundle.kind, "bytes", size, "duration", time.Since(start).String())
	}
	webSrv.BeginTx = func() (*orm.Env, func() error, func() error, error) {
		txStore, commit, rollback, err := pgStore.BeginTx(context.Background())
		if err != nil {
			return nil, nil, nil, err
		}
		return orm.NewEnvironmentWithStore(reg, txStore), commit, rollback, nil
	}
	webSrv.Register(mux)

	srv := &http.Server{
		Addr:    fmt.Sprintf(":%d", cfg.HTTPPort),
		Handler: loggingHandler(mux),
	}
	errCh := make(chan error, 1)
	go func() {
		slog.Info("kisbook listening", "addr", srv.Addr, "db", cfg.DBName, "config", cfg.ConfigPath)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case <-ctx.Done():
		slog.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	case err := <-errCh:
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	}
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "kisbook:", err)
		os.Exit(1)
	}
}
