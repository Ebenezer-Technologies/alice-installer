package workspace

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const (
	testJWT      = "jwt-invented-0123456789-0123456789"
	testToken    = "token-invented-0123456789"
	testBackend  = "JWT_SECRET=" + testJWT + "\nALICE_SERVICE_TOKEN=" + testToken + "\nALICE_SERVICE_TOKEN_HOSTS=\nALICE_INGEST_AUTH=warn\n"
	testSocket   = "ALICE_SERVICE_TOKEN=" + testToken + "\n"
	wantOverride = "# Created by the automatic deploy of the backend (alice-autodeploy).\n" +
		"# docker compose loads this file by itself, together with docker-compose.yml.\n" +
		"services:\n  backend:\n    env_file:\n      - backend-auth.conf\n  websocket:\n    env_file:\n      - websocket-auth.conf\n"
	oldCompose = "services:\n  backend:\n    image: backend\n  websocket:\n    image: websocket\n"
	newCompose = "services:\n  backend:\n    image: backend\n    env_file:\n      - backend-auth.conf\n  websocket:\n    image: websocket\n    env_file:\n      - websocket-auth.conf\n"
)

var hexValue = regexp.MustCompile(`^[0-9a-f]{64}$`)

func put(t *testing.T, dir, name, content string) {
	t.Helper()
	if content == "" {
		return
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// snapshot maps every entry of dir to its content.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, entry := range entries {
		data, _ := os.ReadFile(filepath.Join(dir, entry.Name()))
		got[entry.Name()] = string(data)
	}
	return got
}

func pairs(t *testing.T, path string) (keys []string, values map[string]string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	values = map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		key, value, _ := strings.Cut(line, "=")
		keys = append(keys, key)
		values[key] = value
	}
	return keys, values
}

func assertMode(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("%s mode = %o, want 600", path, info.Mode().Perm())
	}
}

func TestEnsureAuthFilesNewInstallation(t *testing.T) {
	var seen []string
	for range 2 {
		dir := t.TempDir()
		backendPath := filepath.Join(dir, "backend-auth.conf")
		socketPath := filepath.Join(dir, "websocket-auth.conf")
		created, err := EnsureAuthFiles(dir, false)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(created, []string{backendPath, socketPath}) {
			t.Fatalf("created = %v", created)
		}
		assertMode(t, backendPath)
		assertMode(t, socketPath)
		keys, backend := pairs(t, backendPath)
		if !slices.Equal(keys, []string{"JWT_SECRET", "ALICE_SERVICE_TOKEN", "ALICE_SERVICE_TOKEN_HOSTS", "ALICE_INGEST_AUTH", "ALICE_MEDIA_AUTH"}) {
			t.Fatalf("backend keys = %v", keys)
		}
		keys, socket := pairs(t, socketPath)
		if !slices.Equal(keys, []string{"ALICE_SERVICE_TOKEN", "ALICE_MEDIA_AUTH"}) {
			t.Fatalf("websocket keys = %v", keys)
		}
		if !hexValue.MatchString(backend["JWT_SECRET"]) || !hexValue.MatchString(backend["ALICE_SERVICE_TOKEN"]) {
			t.Fatal("secrets are not 32 random bytes in hex")
		}
		if backend["ALICE_SERVICE_TOKEN"] != socket["ALICE_SERVICE_TOKEN"] {
			t.Fatal("the service token differs between the two files")
		}
		if backend["ALICE_SERVICE_TOKEN_HOSTS"] != "" || backend["ALICE_INGEST_AUTH"] != "warn" ||
			backend["ALICE_MEDIA_AUTH"] != "enforce" || socket["ALICE_MEDIA_AUTH"] != "enforce" {
			t.Fatal("unexpected default modes")
		}
		seen = append(seen, backend["JWT_SECRET"], backend["ALICE_SERVICE_TOKEN"])

		before := snapshot(t, dir)
		if len(before) != 2 {
			t.Fatalf("entries = %d, want only the two files", len(before))
		}
		// A second run, now over an existing installation, changes no byte.
		put(t, dir, "docker-compose.yml", newCompose)
		before["docker-compose.yml"] = newCompose
		created, err = EnsureAuthFiles(dir, true)
		if err != nil || len(created) != 0 {
			t.Fatalf("second run: created = %v, err = %v", created, err)
		}
		for name, content := range snapshot(t, dir) {
			if before[name] != content {
				t.Errorf("%s changed on the second run", name)
			}
		}
	}
	slices.Sort(seen)
	if len(slices.Compact(seen)) != 4 {
		t.Fatal("values repeat between installations")
	}
}

func TestEnsureAuthFilesExistingDeploymentStartsInWarn(t *testing.T) {
	for _, tt := range []struct {
		name    string
		compose string
		legacy  bool
	}{
		{name: "installed compose file", compose: oldCompose},
		{name: "legacy migration", legacy: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			put(t, dir, "docker-compose.yml", tt.compose)
			if _, err := EnsureAuthFiles(dir, tt.legacy); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"backend-auth.conf", "websocket-auth.conf"} {
				_, values := pairs(t, filepath.Join(dir, name))
				if values["ALICE_MEDIA_AUTH"] != "warn" {
					t.Errorf("%s ALICE_MEDIA_AUTH = %q, want warn", name, values["ALICE_MEDIA_AUTH"])
				}
			}
		})
	}
}

func TestEnsureAuthFilesCompletesTheMissingFile(t *testing.T) {
	for _, tt := range []struct {
		name, backend, socket, wantSocket, wantMedia string
	}{
		{name: "backend of install.sh", backend: testBackend, wantSocket: testSocket},
		{name: "backend with media mode", backend: testBackend + "ALICE_MEDIA_AUTH=warn\n", wantSocket: testSocket + "ALICE_MEDIA_AUTH=warn\n"},
		{name: "websocket of install.sh", socket: testSocket},
		{name: "websocket with media mode", socket: testSocket + "ALICE_MEDIA_AUTH=warn\n", wantMedia: "warn"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			put(t, dir, "backend-auth.conf", tt.backend)
			put(t, dir, "websocket-auth.conf", tt.socket)
			if _, err := EnsureAuthFiles(dir, false); err != nil {
				t.Fatal(err)
			}
			got := snapshot(t, dir)
			if tt.backend != "" {
				if got["backend-auth.conf"] != tt.backend || got["websocket-auth.conf"] != tt.wantSocket {
					t.Fatal("backend changed or websocket not completed from it")
				}
				assertMode(t, filepath.Join(dir, "websocket-auth.conf"))
				return
			}
			if got["websocket-auth.conf"] != tt.socket {
				t.Fatal("websocket file changed")
			}
			assertMode(t, filepath.Join(dir, "backend-auth.conf"))
			_, backend := pairs(t, filepath.Join(dir, "backend-auth.conf"))
			if backend["ALICE_SERVICE_TOKEN"] != testToken || !hexValue.MatchString(backend["JWT_SECRET"]) ||
				backend["ALICE_INGEST_AUTH"] != "warn" || backend["ALICE_MEDIA_AUTH"] != tt.wantMedia {
				t.Fatal("backend not completed from the websocket file")
			}
		})
	}
}

func TestEnsureAuthFilesStopsOnUnusableFiles(t *testing.T) {
	line := func(old, new string) string { return strings.Replace(testBackend, old, new, 1) }
	for _, tt := range []struct {
		name, backend, socket, want string
	}{
		{name: "short JWT_SECRET", backend: line(testJWT, "short-jwt"), want: "JWT_SECRET"},
		{name: "no JWT_SECRET", backend: line("JWT_SECRET=", "OTHER="), socket: testSocket, want: "JWT_SECRET"},
		{name: "short token", backend: line(testToken, "short-tok"), want: "ALICE_SERVICE_TOKEN"},
		{name: "no ingest mode", backend: line("ALICE_INGEST_AUTH=", "OTHER="), want: "ALICE_INGEST_AUTH"},
		{name: "different tokens", backend: testBackend, socket: "ALICE_SERVICE_TOKEN=another-invented-token\n", want: "not the same"},
		{name: "websocket without token", backend: testBackend, socket: "OTHER=1\n", want: "ALICE_SERVICE_TOKEN"},
		{name: "only websocket, short token", socket: "ALICE_SERVICE_TOKEN=short-tok\n", want: "ALICE_SERVICE_TOKEN"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			put(t, dir, "backend-auth.conf", tt.backend)
			put(t, dir, "websocket-auth.conf", tt.socket)
			before := snapshot(t, dir)
			created, err := EnsureAuthFiles(dir, false)
			if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), dir) {
				t.Fatalf("err = %v, want it to name %q and the file", err, tt.want)
			}
			for _, value := range []string{testJWT, testToken, "short-jwt", "short-tok", "another-invented-token"} {
				if strings.Contains(err.Error(), value) {
					t.Error("the error contains a value")
				}
			}
			after := snapshot(t, dir)
			if len(created) != 0 || len(after) != len(before) {
				t.Fatalf("something was created: %v", created)
			}
			for name, content := range before {
				if after[name] != content {
					t.Errorf("%s changed", name)
				}
			}
		})
	}
}

func TestEnsureAuthFilesRequiresPrivateMode(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "backend-auth.conf", testBackend)
	path := filepath.Join(dir, "backend-auth.conf")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := EnsureAuthFiles(dir, false)
	if err == nil || !strings.Contains(err.Error(), "chmod 600 "+path) {
		t.Fatalf("err = %v, want the chmod instruction", err)
	}
	if len(snapshot(t, dir)) != 1 {
		t.Fatal("something was created")
	}
}

func TestEnsureAuthFilesFailedWriteLeavesNothing(t *testing.T) {
	t.Run("second file cannot be published", func(t *testing.T) {
		dir := t.TempDir()
		link := filepath.Join(dir, "websocket-auth.conf")
		if err := os.Symlink(filepath.Join(dir, "absent", "target"), link); err != nil {
			t.Fatal(err)
		}
		created, err := EnsureAuthFiles(dir, false)
		if err == nil || len(created) != 0 {
			t.Fatalf("created = %v, err = %v", created, err)
		}
		if got := snapshot(t, dir); len(got) != 1 {
			t.Fatalf("left %d entries, want only the symlink", len(got))
		}
	})
	t.Run("directory is not writable", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root writes to read-only directories")
		}
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		if _, err := EnsureAuthFiles(dir, false); err == nil {
			t.Fatal("expected an error")
		}
		if len(snapshot(t, dir)) != 0 {
			t.Fatal("something was left behind")
		}
	})
}

func TestPrepareAuthWithOtherOverrideNames(t *testing.T) {
	lines := "services:\n  backend:\n    env_file: backend-auth.conf\n  websocket:\n    env_file: websocket-auth.conf\n"
	for _, name := range []string{"compose.override.yml", "compose.override.yaml", "docker-compose.override.yaml"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			put(t, dir, "docker-compose.yml", oldCompose)
			put(t, dir, name, "services:\n  web:\n    image: mine\n")
			resolved := ResolvedArtifacts{BaseFile: filepath.Join(dir, "docker-compose.yml")}
			_, _, err := PrepareAuth([]string{resolved.BaseFile}, resolved)
			if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "env_file") {
				t.Fatalf("err = %v, want it to name %s", err, name)
			}
			if len(snapshot(t, dir)) != 2 {
				t.Fatal("something was created")
			}

			put(t, dir, name, lines)
			files, _, err := PrepareAuth([]string{resolved.BaseFile}, resolved)
			if err != nil || !slices.Equal(files, []string{resolved.BaseFile, filepath.Join(dir, name)}) {
				t.Fatalf("files = %v, err = %v", files, err)
			}
			if _, ok := snapshot(t, dir)["docker-compose.override.yml"]; ok {
				t.Fatal("a second override was written")
			}
		})
	}
}

func TestEnsureAuthFilesRejectsValuesComposeWouldChange(t *testing.T) {
	for _, bad := range []string{"$", `"`, "'", " ", "#"} {
		for _, tt := range []struct{ key, old, file string }{
			{"JWT_SECRET", testJWT, "backend-auth.conf"},
			{"ALICE_SERVICE_TOKEN", testToken, "backend-auth.conf"},
			{"ALICE_SERVICE_TOKEN", testToken, "websocket-auth.conf"},
		} {
			dir := t.TempDir()
			content := testSocket
			if tt.file == "backend-auth.conf" {
				content = testBackend
			}
			put(t, dir, tt.file, strings.Replace(content, tt.old, "private-part"+bad+tt.old, 1))
			_, err := EnsureAuthFiles(dir, false)
			if err == nil || !strings.Contains(err.Error(), tt.key+" must not contain") || !strings.Contains(err.Error(), filepath.Join(dir, tt.file)) {
				t.Fatalf("%q in %s of %s: err = %v", bad, tt.key, tt.file, err)
			}
			if strings.Contains(err.Error(), "private-part") || strings.Contains(err.Error(), tt.old) {
				t.Fatal("the error shows the value")
			}
			if len(snapshot(t, dir)) != 1 {
				t.Fatal("something was created")
			}
		}
	}
}

func TestPrepareAuth(t *testing.T) {
	foreign := "services:\n  backend:\n    env_file: backend-auth.conf\n  websocket:\n    env_file:\n      - path: ./websocket-auth.conf\n"
	for _, tt := range []struct {
		name, compose, override string
		wantOverride            string
		wantUsed                bool
		wantErr                 string
	}{
		{name: "current compose file", compose: newCompose},
		{name: "old compose file", compose: oldCompose, wantOverride: wantOverride, wantUsed: true},
		{name: "old compose file with the override of install.sh", compose: oldCompose, override: wantOverride, wantOverride: wantOverride, wantUsed: true},
		{name: "old compose file with an override that has the env_file lines", compose: oldCompose, override: foreign, wantOverride: foreign, wantUsed: true},
		{name: "old compose file with an unrelated override", compose: oldCompose, override: "services:\n  web:\n    image: mine\n", wantErr: "env_file"},
		{name: "compose file without these services", compose: "services: {}\n"},
		{name: "unreadable compose file", compose: "services: [", wantErr: "docker-compose.yml"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			put(t, dir, ".env", "WORKSPACE=test\n")
			put(t, dir, "docker-compose.yml", tt.compose)
			put(t, dir, "docker-compose.override.yml", tt.override)
			before := snapshot(t, dir)
			resolved, err := ResolveArtifacts(dir)
			if err != nil {
				t.Fatal(err)
			}

			files, created, err := PrepareAuth([]string{resolved.BaseFile}, resolved)
			after := snapshot(t, dir)
			for name, content := range before {
				if after[name] != content {
					t.Errorf("%s changed", name)
				}
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				if len(after) != len(before) {
					t.Fatal("something was created")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			override := filepath.Join(dir, "docker-compose.override.yml")
			wantFiles := []string{resolved.BaseFile}
			if tt.wantUsed {
				wantFiles = append(wantFiles, override)
			}
			if !slices.Equal(files, wantFiles) {
				t.Errorf("files = %v, want %v", files, wantFiles)
			}
			if after["docker-compose.override.yml"] != tt.wantOverride {
				t.Errorf("override = %q", after["docker-compose.override.yml"])
			}
			wantCreated := []string{filepath.Join(dir, "backend-auth.conf"), filepath.Join(dir, "websocket-auth.conf")}
			if tt.wantOverride != "" && tt.override == "" {
				wantCreated = append(wantCreated, override)
				assertMode(t, override)
			}
			if !slices.Equal(created, wantCreated) {
				t.Errorf("created = %v, want %v", created, wantCreated)
			}
			_, values := pairs(t, filepath.Join(dir, "backend-auth.conf"))
			if values["ALICE_MEDIA_AUTH"] != "warn" {
				t.Error("an existing installation must start in warn")
			}
		})
	}
}
