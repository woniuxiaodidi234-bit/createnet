// Package probe implements the measurement agent that runs on the origin,
// landing and relay machines.
package probe

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Config is the probe configuration file (docs/04 section 7).
type Config struct {
	Hub        string `json:"hub"`
	Token      string `json:"token"`
	Pin        string `json:"pin"`
	ListenPort int    `json:"listen_port"`
}

// DefaultListenPort is the default echo responder port.
const DefaultListenPort = 9481

// DefaultConfigPath returns the platform default config location.
func DefaultConfigPath() string {
	switch runtime.GOOS {
	case "windows":
		pd := os.Getenv("ProgramData")
		if pd == "" {
			pd = `C:\ProgramData`
		}
		return filepath.Join(pd, "nettest", "probe.json")
	case "darwin":
		return "/Library/Application Support/nettest/probe.json"
	default:
		return "/etc/nettest/probe.json"
	}
}

// LoadConfig reads a config file.
func LoadConfig(path string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("配置文件 %s 格式错误: %w", path, err)
	}
	return c, nil
}

// Save writes the config file with restrictive permissions.
func (c Config) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// Normalize fills defaults and validates.
func (c *Config) Normalize() error {
	c.Hub = strings.TrimRight(strings.TrimSpace(c.Hub), "/")
	c.Token = strings.TrimSpace(c.Token)
	c.Pin = strings.TrimSpace(c.Pin)
	if c.ListenPort == 0 {
		c.ListenPort = DefaultListenPort
	}
	if c.Hub == "" {
		return errors.New("缺少汇总端地址（--hub）")
	}
	if !strings.HasPrefix(c.Hub, "https://") && !strings.HasPrefix(c.Hub, "http://") {
		return errors.New("汇总端地址必须以 https:// 或 http:// 开头")
	}
	if c.Token == "" {
		return errors.New("缺少探针令牌（--token）")
	}
	if c.Pin != "" && !strings.HasPrefix(c.Pin, "sha256//") {
		return errors.New("证书指纹格式应为 sha256//...")
	}
	if c.ListenPort < 0 || c.ListenPort > 65535 {
		return errors.New("监听端口无效")
	}
	return nil
}
