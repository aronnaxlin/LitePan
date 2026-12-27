package main

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"litepan/internal/app"
	"litepan/internal/builtin"
	"litepan/internal/config"
	"litepan/internal/logx"

	_ "litepan/drivers" //
)

const shutdownBudget = 25 * time.Second

func main() {
	cfg := config.Load()
	if len(os.Args) > 1 {
		key, _, hasValue := strings.Cut(os.Args[1], "=")
		switch key {
		case "serve":
			if hasValue {
				os.Exit(2)
			}
			os.Args = append(os.Args[:1], os.Args[2:]...)
		case "--listen", "-listen", "--data-dir", "-data-dir", "--strm-dir", "-strm-dir", "--gateway-listen", "-gateway-listen":
		default:
			os.Exit(builtin.Run(cfg.DataDir, os.Args[1:]))
		}
	}

	listen := flag.String("listen", cfg.ListenAddr, "HTTP 监听地址")
	dataDir := flag.String("data-dir", cfg.DataDir, "数据目录")
	strmDir := flag.String("strm-dir", "", "STRM 输出根目录（默认在数据目录同级）")
	gatewayListen := flag.String("gateway-listen", cfg.GatewayListen, "可选外部 CLI 网关与点播门户监听地址（逗号分隔，如 :8765）")
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}

	cfg.ListenAddr = *listen
	cfg.GatewayListen = strings.TrimSpace(*gatewayListen)
	if *dataDir != cfg.DataDir {
		cfg.DataDir = *dataDir
		cfg.DBPath = filepath.Join(*dataDir, "litepan.db")
		if strings.TrimSpace(os.Getenv("LITEPAN_STRM_DIR")) == "" {
			cfg.StrmDir = config.StrmDirForData(*dataDir)
		}
	}
	if strings.TrimSpace(*strmDir) != "" {
		cfg.StrmDir = *strmDir
	}

	logs, err := logx.New(logx.Options{
		Dir:   filepath.Join(cfg.DataDir, "log"),
		Level: cfg.LogLevel,
	})
	if err != nil {
		panic(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	a, err := app.New(ctx, app.Options{Config: cfg, Logs: logs})
	if err != nil {
		logs.Root().Error("启动失败", "err", err)
		os.Exit(1)
	}

	runErr := a.Run(ctx)
	restarting := errors.Is(runErr, app.ErrRestartRequested)
	stop()

	shCtx, cancel := context.WithTimeout(context.Background(), shutdownBudget)
	defer cancel()
	if err := a.Shutdown(shCtx); err != nil {
		logs.Root().Error("关闭出错", "err", err)
		os.Exit(1)
	}
	if runErr != nil && !restarting {
		logs.Root().Error("运行出错", "err", runErr)
		os.Exit(1)
	}
}
