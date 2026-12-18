package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/njust-store/student-verifier/internal/auth"
	"github.com/njust-store/student-verifier/internal/config"
	"github.com/njust-store/student-verifier/internal/db"
	"github.com/njust-store/student-verifier/internal/httpapi"
	"github.com/njust-store/student-verifier/internal/identity"
	"github.com/njust-store/student-verifier/internal/logger"
	"github.com/njust-store/student-verifier/internal/mail"
	"github.com/njust-store/student-verifier/internal/schoolauth"
	"github.com/njust-store/student-verifier/internal/settings"
	"github.com/njust-store/student-verifier/internal/store"
	"github.com/njust-store/student-verifier/web"
)

// version 在构建时可通过 -ldflags "-X main.version=..." 覆盖。
var version = "0.5.0"

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "服务启动失败: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	log := logger.New(cfg.LogLevel)
	slog.SetDefault(log)
	log.Info("配置已加载",
		"env", cfg.AppEnv,
		"env_file", cfg.EnvFile,
		"port", cfg.Port,
		"listen_host", cfg.ListenHost,
		"sqlite_path", cfg.SQLitePath,
	)
	if cfg.EphemeralSecret {
		log.Warn("未配置 SESSION_SECRET，已生成进程级临时密钥，重启后登录态失效")
	}

	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	handle, err := db.Open(rootCtx, cfg.SQLitePath)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := handle.Close(); closeErr != nil {
			log.Error("关闭数据库失败", "error", closeErr.Error())
		}
	}()

	if err := db.Migrate(rootCtx, handle); err != nil {
		return err
	}
	log.Info("数据库迁移完成")

	settingsService, err := settings.New(rootCtx, handle, cfg.Seed, log)
	if err != nil {
		return err
	}
	dataStore := store.New(handle)

	issuer, err := auth.NewIssuer(cfg.SessionSecret, "student-verifier")
	if err != nil {
		return err
	}

	provider := identity.NewCasdoor(cfg.Casdoor, log)
	httpapi.BackfillLegacyUIDs(rootCtx, dataStore, provider, log)
	sender := mail.NewSender(log)
	validator := schoolauth.NewValidator(func(ctx context.Context) string {
		return settingsService.SchoolAuthBaseURL(ctx)
	}, 10*time.Second)

	router := httpapi.NewRouter(httpapi.Deps{
		Config:     cfg,
		Logger:     log,
		Settings:   settingsService,
		Store:      dataStore,
		Tokens:     issuer,
		Identity:   provider,
		Mailer:     sender,
		SchoolAuth: validator,
		Version:    version,
		Assets:     web.Files,
	})

	server := &http.Server{
		Addr:              cfg.ListenAddr(),
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       90 * time.Second,
	}

	go housekeeping(rootCtx, log, dataStore, settingsService, provider)

	if err := serveUntilSignal(rootCtx, server, nil, log); err != nil {
		return err
	}
	log.Info("服务已停止")
	return nil
}

// serveUntilSignal 启动 HTTP 服务并等待停止信号，先完成在途请求再返回。
// 传入 listener 用于测试固定端口，生产环境传 nil 由服务自行监听。
func serveUntilSignal(ctx context.Context, server *http.Server, listener net.Listener, log *slog.Logger) error {
	serveErr := make(chan error, 1)
	go func() {
		log.Info("HTTP 服务已启动", "addr", server.Addr)
		var err error
		if listener != nil {
			err = server.Serve(listener)
		} else {
			err = server.ListenAndServe()
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- fmt.Errorf("HTTP 服务异常退出: %w", err)
			return
		}
		serveErr <- nil
	}()

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
		log.Info("收到停止信号，开始优雅停机")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Error("优雅停机超时", "error", err.Error())
		if closeErr := server.Close(); closeErr != nil {
			log.Error("强制关闭监听失败", "error", closeErr.Error())
		}
	}
	return <-serveErr
}

// housekeeping 周期清理过期票据与验证码，并删除超过 48 小时仍未绑定学号的临时账号。
func housekeeping(ctx context.Context, log *slog.Logger, dataStore *store.Store, settingsService *settings.Service, provider identity.Provider) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			purgeCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			ticketBefore := time.Now().UTC().Add(-settingsService.TicketRetention(purgeCtx)).Format(time.RFC3339)
			removed, err := dataStore.PurgeTickets(purgeCtx, ticketBefore)
			if err != nil {
				log.Warn("清理票据失败", "error", err.Error())
			}
			codeBefore := time.Now().UTC().Add(-7 * 24 * time.Hour).Format(time.RFC3339)
			codes, codeErr := dataStore.PurgeEmailCodes(purgeCtx, codeBefore)
			if codeErr != nil {
				log.Warn("清理验证码失败", "error", codeErr.Error())
			}
			cleaned := httpapi.CleanupPendingUsers(purgeCtx, log, dataStore, provider, time.Now)
			cancel()

			if err == nil || codeErr == nil || cleaned > 0 {
				log.Info("清理过期数据", "tickets", removed, "codes", codes, "pending_users", cleaned)
			}
		}
	}
}
