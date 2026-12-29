package assets_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/jcaltamar/alice-installer/internal/assets"
	"gopkg.in/yaml.v3"
)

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
