package main

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo"
)

// The desktop app is packaged without a console, so the only durable trace of a
// startup failure is the log file under the app's logs directory.
func TestSetupFileLoggingWritesToLogsDir(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	mygo.App.SetName("HDU Library Sniper")
	prevFlags := log.Flags()
	t.Cleanup(func() {
		log.SetOutput(os.Stderr)
		log.SetFlags(prevFlags)
	})

	path, closeLog := setupFileLogging()
	if path == "" {
		t.Fatal("setupFileLogging resolved no log file")
	}
	want := filepath.Join(root, "config", "HDU Library Sniper", "logs", "app.log")
	if path != want {
		t.Fatalf("log path = %q, want %q", path, want)
	}

	log.Printf("hello from the test")
	data, err := os.ReadFile(path)
	if err != nil {
		closeLog()
		t.Fatalf("read log file: %v", err)
	}
	closeLog()
	if !strings.Contains(string(data), "hello from the test") {
		t.Fatalf("log file %q does not contain the logged line: %q", path, data)
	}
}
