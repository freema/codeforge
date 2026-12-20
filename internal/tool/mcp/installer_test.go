package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sentryServer() Server {
	return Server{
		Name:    "sentry",
		Command: "npx",
		Package: "@sentry/mcp-server",
		Env:     map[string]string{"SENTRY_ACCESS_TOKEN": "tok"},
	}
}

func TestWriteMCPConfigForCLI_Cursor(t *testing.T) {
	dir := t.TempDir()

	if err := WriteMCPConfigForCLI(dir, "cursor", []Server{sentryServer()}); err != nil {
		t.Fatalf("WriteMCPConfigForCLI: %v", err)
	}

	cursorPath := filepath.Join(dir, ".cursor", "cli.json")
	if _, err := os.Stat(cursorPath); err != nil {
		t.Fatalf("expected .cursor/cli.json to exist: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".mcp.json")); !os.IsNotExist(err) {
		t.Errorf("did not expect .mcp.json for cursor CLI")
	}

	data, _ := os.ReadFile(cursorPath)
	if !strings.Contains(string(data), "mcpServers") || !strings.Contains(string(data), "@sentry/mcp-server") {
		t.Errorf("unexpected cursor config contents: %s", data)
	}

	if got := ConfigPath(dir, "cursor"); got != cursorPath {
		t.Errorf("ConfigPath = %q, want %q", got, cursorPath)
	}

	assertGitignored(t, dir, ".cursor/cli.json")
}

func TestWriteMCPConfigForCLI_Cursor_MergesExisting(t *testing.T) {
	dir := t.TempDir()
	cursorDir := filepath.Join(dir, ".cursor")
	if err := os.MkdirAll(cursorDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A repo's own committed config with non-MCP settings.
	if err := os.WriteFile(filepath.Join(cursorDir, "cli.json"),
		[]byte(`{"permissions":{"deny":["Write"]},"mcpServers":{"old":{"command":"x"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := WriteMCPConfigForCLI(dir, "cursor", []Server{sentryServer()}); err != nil {
		t.Fatalf("WriteMCPConfigForCLI: %v", err)
	}

	var got map[string]interface{}
	data, _ := os.ReadFile(filepath.Join(cursorDir, "cli.json"))
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("result is not valid JSON: %v", err)
	}
	if _, ok := got["permissions"]; !ok {
		t.Error("existing 'permissions' key was destroyed by the MCP write (must merge, not clobber)")
	}
	servers, _ := got["mcpServers"].(map[string]interface{})
	if _, ok := servers["sentry"]; !ok {
		t.Error("mcpServers.sentry was not written")
	}
	if _, ok := servers["old"]; ok {
		t.Error("mcpServers should be set wholesale (stale 'old' server should be gone)")
	}
}

func TestWriteMCPConfigForCLI_DefaultCLI(t *testing.T) {
	dir := t.TempDir()

	if err := WriteMCPConfigForCLI(dir, "claude-code", []Server{sentryServer()}); err != nil {
		t.Fatalf("WriteMCPConfigForCLI: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, ".mcp.json")); err != nil {
		t.Fatalf("expected .mcp.json to exist: %v", err)
	}
	assertGitignored(t, dir, ".mcp.json")
}

func TestEnsureGitignore_Idempotent(t *testing.T) {
	dir := t.TempDir()

	for i := 0; i < 3; i++ {
		if err := ensureGitignore(dir, ".mcp.json"); err != nil {
			t.Fatalf("ensureGitignore: %v", err)
		}
	}

	data, _ := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if got := strings.Count(string(data), ".mcp.json"); got != 1 {
		t.Errorf("expected .mcp.json once in .gitignore, got %d", got)
	}
}

func assertGitignored(t *testing.T, dir, entry string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil {
		t.Fatalf("reading .gitignore: %v", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == entry {
			return
		}
	}
	t.Errorf(".gitignore missing %q; contents:\n%s", entry, data)
}

func fakeGlobalPackage(t *testing.T, root, name, packageJSON string, files ...string) {
	t.Helper()
	dir := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(packageJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("#!/usr/bin/env node\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func withGlobalNodeModules(t *testing.T, root string) {
	t.Helper()
	orig := globalNodeModules
	globalNodeModules = func() string { return root }
	t.Cleanup(func() { globalNodeModules = orig })
}

func TestBuildMCPServers_PreinstalledPackage(t *testing.T) {
	root := t.TempDir()
	withGlobalNodeModules(t, root)
	fakeGlobalPackage(t, root, "@playwright/mcp",
		`{"name":"@playwright/mcp","version":"0.0.88","bin":{"playwright-mcp":"cli.js"}}`, "cli.js")
	fakeGlobalPackage(t, root, "single-bin",
		`{"name":"single-bin","version":"1.0.0","bin":"index.js"}`, "index.js")
	fakeGlobalPackage(t, root, "@scope/multi",
		`{"name":"@scope/multi","version":"1.0.0","bin":{"other":"a.js","multi":"b.js"}}`, "a.js", "b.js")
	fakeGlobalPackage(t, root, "ambiguous",
		`{"name":"ambiguous","version":"1.0.0","bin":{"x":"a.js","y":"b.js"}}`, "a.js", "b.js")
	fakeGlobalPackage(t, root, "escape",
		`{"name":"escape","version":"1.0.0","bin":"../single-bin/index.js"}`)

	tests := []struct {
		name        string
		pkg         string
		args        []string
		wantCommand string
		wantArgs    []string
	}{
		{"scoped package by name", "@playwright/mcp", []string{"--headless"},
			filepath.Join(root, "@playwright", "mcp", "cli.js"), []string{"--headless"}},
		{"matching pinned version", "@playwright/mcp@0.0.88", nil,
			filepath.Join(root, "@playwright", "mcp", "cli.js"), []string{}},
		{"string bin", "single-bin", nil,
			filepath.Join(root, "single-bin", "index.js"), []string{}},
		{"bin named after package", "@scope/multi", nil,
			filepath.Join(root, "@scope", "multi", "b.js"), []string{}},
		{"different pinned version falls back to npx", "@playwright/mcp@0.0.70", nil,
			"npx", []string{"-y", "@playwright/mcp@0.0.70"}},
		{"dist tag falls back to npx", "@playwright/mcp@latest", nil,
			"npx", []string{"-y", "@playwright/mcp@latest"}},
		{"ambiguous bin falls back to npx", "ambiguous", nil,
			"npx", []string{"-y", "ambiguous"}},
		{"bin outside the package falls back to npx", "escape", nil,
			"npx", []string{"-y", "escape"}},
		{"not installed falls back to npx", "@sentry/mcp-server", []string{"--x"},
			"npx", []string{"-y", "@sentry/mcp-server", "--x"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildMCPServers([]Server{{Name: "s", Command: "npx", Package: tt.pkg, Args: tt.args}})
			entry := got["s"].(map[string]interface{})
			if entry["command"] != tt.wantCommand {
				t.Errorf("command = %v, want %v", entry["command"], tt.wantCommand)
			}
			args := entry["args"].([]string)
			if strings.Join(args, " ") != strings.Join(tt.wantArgs, " ") || len(args) != len(tt.wantArgs) {
				t.Errorf("args = %q, want %q", args, tt.wantArgs)
			}
		})
	}
}

func TestBuildMCPServers_NoNodeFallsBackToNpx(t *testing.T) {
	withGlobalNodeModules(t, "")

	got := buildMCPServers([]Server{{Name: "s", Command: "npx", Package: "@playwright/mcp"}})
	entry := got["s"].(map[string]interface{})
	if entry["command"] != "npx" {
		t.Errorf("command = %v, want npx", entry["command"])
	}
}
