package config

import (
	"os"
	"path/filepath"
	"strings"
)

type Config struct {
	DataDir             string
	StrmDir             string
	DBPath              string
	ListenAddr          string
	LogLevel            string
	GatewayListen       string
	GatewayToken        string
	QueueToken          string
	PortalSessionSecret string
	PortalPrefix        string
}

func Default() Config {
	dataDir := "./data"
	return Config{
		DataDir:      dataDir,
		StrmDir:      "./strm",
		DBPath:       filepath.Join(dataDir, "litepan.db"),
		ListenAddr:   ":5211",
		LogLevel:     "info",
		PortalPrefix: "/portal",
	}
}

// StrmDirForData 返回数据目录同级的 STRM 目录。
func StrmDirForData(dataDir string) string {
	return filepath.Join(filepath.Dir(filepath.Clean(dataDir)), "strm")
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

// Load 在默认值基础上应用 LITEPAN_* 环境变量覆盖。
func Load() Config {
	c := Default()
	if v := strings.TrimSpace(os.Getenv("LITEPAN_DATA_DIR")); v != "" {
		c.DataDir = v
		c.DBPath = filepath.Join(v, "litepan.db")
		if strings.TrimSpace(os.Getenv("LITEPAN_STRM_DIR")) == "" {
			c.StrmDir = StrmDirForData(v)
		}
	}
	if v := strings.TrimSpace(os.Getenv("LITEPAN_STRM_DIR")); v != "" {
		c.StrmDir = v
	}
	if v := os.Getenv("LITEPAN_DB_PATH"); v != "" {
		c.DBPath = v
	}
	if v := os.Getenv("LITEPAN_LISTEN"); v != "" {
		c.ListenAddr = v
	}
	if v := os.Getenv("LITEPAN_LOG_LEVEL"); v != "" {
		c.LogLevel = strings.ToLower(v)
	}
	if v := strings.TrimSpace(os.Getenv("LITEPAN_GATEWAY_LISTEN")); v != "" {
		c.GatewayListen = v
	}
	c.GatewayToken = firstEnv("LITEPAN_GATEWAY_TOKEN", "GATEWAY_TOKEN")
	c.QueueToken = firstEnv("LITEPAN_QUEUE_TOKEN", "QUEUE_TOKEN")
	c.PortalSessionSecret = firstEnv("LITEPAN_PORTAL_SESSION_SECRET", "SESSION_SECRET")
	if v := strings.TrimSpace(os.Getenv("LITEPAN_PORTAL_PREFIX")); v != "" {
		c.PortalPrefix = v
	}
	return c
}
