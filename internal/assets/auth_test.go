package assets_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/jcaltamar/alice-installer/internal/assets"
	"gopkg.in/yaml.v3"
)

// The image's first start runs a temporary server that answers on the unix socket only.
func TestDockerComposeYAML_PostgresHealthcheckGoesOverTCP(t *testing.T) {
	var compose struct {
		Services map[string]struct {
			Healthcheck struct {
				Test any `yaml:"test"`
			} `yaml:"healthcheck"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(assets.DockerComposeYAML, &compose); err != nil {
		t.Fatal(err)
	}
	test, _ := compose.Services["postgresql-master"].Healthcheck.Test.([]any)
	at := slices.Index(test, any("-h"))
	if at < 0 || at+1 >= len(test) || test[at+1] != "127.0.0.1" {
		t.Fatalf("healthcheck = %v, want pg_isready over TCP (-h 127.0.0.1)", test)
	}
}

func TestDockerComposeYAML_AuthValuesComeFromPrivateFiles(t *testing.T) {
	var compose struct {
		Services map[string]struct {
			EnvFile     []string `yaml:"env_file"`
			Environment []string `yaml:"environment"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(assets.DockerComposeYAML, &compose); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"backend": {"backend-auth.conf"}, "websocket": {"websocket-auth.conf"}}
	for name, service := range compose.Services {
		if !slices.Equal(service.EnvFile, want[name]) {
			t.Errorf("%s env_file = %v, want %v", name, service.EnvFile, want[name])
		}
		// "environment" wins over env_file and would undo the values of the files.
		for _, entry := range service.Environment {
			for _, key := range []string{"JWT_SECRET", "ALICE_"} {
				if strings.HasPrefix(entry, key) {
					t.Errorf("%s sets %s in environment", name, key)
				}
			}
		}
	}
}
