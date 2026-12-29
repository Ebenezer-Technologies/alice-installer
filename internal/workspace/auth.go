package workspace

// The private files, their format and the override are the ones of the backend's
// automatic deploy (deploy/autodeploy/install.sh), so each tool finds the other's.

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	backendAuthFile  = "backend-auth.conf"
	socketAuthFile   = "websocket-auth.conf"
	authOverrideFile = "docker-compose.override.yml"
	// Compose rewrites these, and its warning quotes part of the value.
	unsafeInValue = "$\"'# \t"

	authOverride = `# Created by the automatic deploy of the backend (alice-autodeploy).
# docker compose loads this file by itself, together with docker-compose.yml.
services:
  backend:
    env_file:
      - ` + backendAuthFile + `
  websocket:
    env_file:
      - ` + socketAuthFile + `
`
)

// EnsureAuthFiles creates the missing private authentication files of dir and
// returns their paths. Existing files are checked and never written.
//
// Media authentication starts in "warn" when screens of an older web can still be
// open: dir already has a compose file, or replacesLegacy is set. Call it before
// writing the compose file.
func EnsureAuthFiles(dir string, replacesLegacy bool) ([]string, error) {
	backendPath := filepath.Join(dir, backendAuthFile)
	socketPath := filepath.Join(dir, socketAuthFile)
	backend, hasBackend, err := readAuthFile(backendPath)
	if err != nil {
		return nil, err
	}
	socket, hasSocket, err := readAuthFile(socketPath)
	if err != nil {
		return nil, err
	}

	if hasBackend {
		if len(backend["JWT_SECRET"]) < 32 || len(backend["ALICE_SERVICE_TOKEN"]) < 16 {
			return nil, fmt.Errorf("%s needs JWT_SECRET (32 characters or more) and ALICE_SERVICE_TOKEN (16 or more)", backendPath)
		}
		if err := checkCharacters(backendPath, backend, "JWT_SECRET", "ALICE_SERVICE_TOKEN"); err != nil {
			return nil, err
		}
		if _, ok := backend["ALICE_INGEST_AUTH"]; !ok {
			return nil, fmt.Errorf("%s has no ALICE_INGEST_AUTH= line: add ALICE_INGEST_AUTH=warn to it", backendPath)
		}
	}
	if hasSocket {
		if len(socket["ALICE_SERVICE_TOKEN"]) < 16 {
			return nil, fmt.Errorf("%s needs ALICE_SERVICE_TOKEN (16 characters or more)", socketPath)
		}
		if err := checkCharacters(socketPath, socket, "ALICE_SERVICE_TOKEN"); err != nil {
			return nil, err
		}
		if hasBackend && socket["ALICE_SERVICE_TOKEN"] != backend["ALICE_SERVICE_TOKEN"] {
			return nil, fmt.Errorf("ALICE_SERVICE_TOKEN is not the same in %s and %s", backendPath, socketPath)
		}
	}

	media := "enforce"
	if _, err := os.Stat(RequiredArtifactPaths(dir).BaseFile); replacesLegacy || !errors.Is(err, fs.ErrNotExist) {
		media = "warn"
	}
	// A file made from the other one takes its media mode, also when it has none.
	mediaLine := func(values map[string]string) string {
		if value, ok := values["ALICE_MEDIA_AUTH"]; ok {
			return "ALICE_MEDIA_AUTH=" + value + "\n"
		}
		return ""
	}

	var created []string
	token := backend["ALICE_SERVICE_TOKEN"]
	if !hasBackend {
		jwt, err := randomHex()
		if err != nil {
			return nil, err
		}
		line := "ALICE_MEDIA_AUTH=" + media + "\n"
		if hasSocket {
			token, line = socket["ALICE_SERVICE_TOKEN"], mediaLine(socket)
		} else if token, err = randomHex(); err != nil {
			return nil, err
		}
		backend = map[string]string{"ALICE_MEDIA_AUTH": media}
		content := "JWT_SECRET=" + jwt + "\nALICE_SERVICE_TOKEN=" + token +
			"\nALICE_SERVICE_TOKEN_HOSTS=\nALICE_INGEST_AUTH=warn\n" + line
		if err := createPrivate(backendPath, content); err != nil {
			return nil, err
		}
		created = append(created, backendPath)
	}
	if !hasSocket {
		if err := createPrivate(socketPath, "ALICE_SERVICE_TOKEN="+token+"\n"+mediaLine(backend)); err != nil {
			for _, path := range created {
				_ = os.Remove(path)
			}
			return nil, err
		}
		created = append(created, socketPath)
	}
	return created, nil
}

func checkCharacters(path string, values map[string]string, keys ...string) error {
	for _, key := range keys {
		if strings.ContainsAny(values[key], unsafeInValue) {
			return fmt.Errorf("%s: %s must not contain $, quotes, spaces or #", path, key)
		}
	}
	return nil
}

// PrepareAuth readies an installed workspace before compose touches containers.
// It returns the compose files to use and the paths it created. A compose file
// installed without the env_file lines is left as it is: the override adds them.
func PrepareAuth(files []string, resolved ResolvedArtifacts) ([]string, []string, error) {
	dir := filepath.Dir(resolved.BaseFile)

	lacking, err := servicesWithoutAuthFile(resolved.BaseFile)
	if err != nil {
		return nil, nil, err
	}
	override, writeOverride := filepath.Join(dir, authOverrideFile), false
	if len(lacking) > 0 {
		existing, err := loadedOverride(dir)
		if err != nil {
			return nil, nil, err
		}
		if existing == "" {
			writeOverride = true
		} else {
			override = existing
			services, err := readServices(override)
			if err != nil {
				return nil, nil, err
			}
			for name, file := range lacking {
				if !listsFile(services[name].EnvFile, file) {
					return nil, nil, fmt.Errorf("%s was not changed, but it does not give %s its values: add %s under services.%s.env_file and run again",
						override, name, file, name)
				}
			}
		}
	}

	created, err := EnsureAuthFiles(dir, false)
	if err != nil {
		return nil, nil, err
	}
	if writeOverride {
		if err := createPrivate(override, authOverride); err != nil {
			return nil, nil, err
		}
		created = append(created, override)
	}
	if len(lacking) > 0 {
		files = append(files, override)
	}
	return files, created, nil
}

// loadedOverride returns the override compose loads by itself in dir, if any:
// the first of these names that exists.
func loadedOverride(dir string) (string, error) {
	for _, name := range []string{"compose.override.yml", "compose.override.yaml", authOverrideFile, "docker-compose.override.yaml"} {
		path := filepath.Join(dir, name)
		_, err := os.Stat(path)
		if err == nil {
			return path, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("cannot read %s: %w", path, err)
		}
	}
	return "", nil
}

type composeServices map[string]struct {
	EnvFile any `yaml:"env_file"`
}

func readServices(path string) (composeServices, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", path, err)
	}
	var document struct {
		Services composeServices `yaml:"services"`
	}
	if err := yaml.Unmarshal(data, &document); err != nil {
		// The parser error can quote the file, which may hold secrets.
		return nil, fmt.Errorf("%s is not a valid compose file", path)
	}
	return document.Services, nil
}

// servicesWithoutAuthFile maps each service of the file that needs a private
// file and does not list it to the name of that file.
func servicesWithoutAuthFile(path string) (map[string]string, error) {
	services, err := readServices(path)
	if err != nil {
		return nil, err
	}
	lacking := map[string]string{}
	for name, file := range map[string]string{"backend": backendAuthFile, "websocket": socketAuthFile} {
		service, ok := services[name]
		if ok && !listsFile(service.EnvFile, file) {
			lacking[name] = file
		}
	}
	return lacking, nil
}

// listsFile reads the three forms of env_file: a name, names, or {path: name}.
func listsFile(envFile any, name string) bool {
	switch value := envFile.(type) {
	case string:
		return filepath.Clean(value) == name
	case []any:
		for _, item := range value {
			if listsFile(item, name) {
				return true
			}
		}
	case map[string]any:
		return listsFile(value["path"], name)
	}
	return false
}

// readAuthFile returns the KEY=value lines of a private file, if it exists.
func readAuthFile(path string) (map[string]string, bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("cannot read %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("%s is not a regular file", path)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, false, fmt.Errorf("%s must be private: run chmod 600 %s", path, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false, fmt.Errorf("cannot read %s: %w", path, err)
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if key, value, ok := strings.Cut(strings.TrimSuffix(line, "\r"), "="); ok {
			values[key] = value
		}
	}
	return values, true, nil
}

func randomHex() (string, error) {
	var value [32]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("generate authentication value: %w", err)
	}
	return hex.EncodeToString(value[:]), nil
}

// createPrivate writes a 0600 file complete or not at all and never replaces one.
func createPrivate(path, content string) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	defer func() { _ = os.Remove(temporary.Name()) }()
	_, err = temporary.WriteString(content)
	if err == nil {
		err = temporary.Sync()
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		// Link, unlike rename, fails when the target already exists.
		err = os.Link(temporary.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	return nil
}
