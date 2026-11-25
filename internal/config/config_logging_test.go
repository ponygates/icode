package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestLogging_DefaultLocalInfo(t *testing.T) {
	c := Default()
	if c.Logging.Level != "info" || c.Logging.MaxSizeMB != 10 || c.Logging.MaxBackups != 3 {
		t.Fatalf("default logging = %+v, want info/10MiB/3 backups", c.Logging)
	}
	if c.Logging.File != "" {
		t.Fatalf("default log file should be derived from HOME, got %q", c.Logging.File)
	}
}

func TestLogging_YAMLKeys(t *testing.T) {
	var c Config
	if err := yaml.Unmarshal([]byte("logging:\n  level: debug\n  file: logs/icode.jsonl\n  max_size_mb: 5\n  max_backups: 7\n"), &c); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	want := LoggingCfg{Level: "debug", File: "logs/icode.jsonl", MaxSizeMB: 5, MaxBackups: 7}
	if c.Logging != want {
		t.Fatalf("logging = %+v, want %+v", c.Logging, want)
	}
}
