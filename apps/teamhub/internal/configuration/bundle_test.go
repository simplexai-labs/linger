package configuration

import (
	"archive/zip"
	"bytes"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/reminder"
	"gopkg.in/yaml.v3"
)

const agentID = "a_0123456789abcdef0123"

func fixture() snapshot {
	s := empty()
	s.Settings.GenerationLanguage = "zh-CN"
	s.Agents[agentID] = agent{ID: agentID, Name: "../Demo", Type: "general", Instructions: "\u4f60\u597d\n", Follows: true}
	at := time.Date(2035, 1, 1, 0, 0, 0, 0, time.UTC)
	r := rule{ID: "r_0123456789abcdef0123", Name: "Once", Instruction: "Review", Target: agentID, Cadence: &reminder.Cadence{Kind: "once", Timezone: "UTC", RunAt: &at}}
	s.Rules[r.ID] = r
	return s
}

func TestBundleAndPrivateMirror(t *testing.T) {
	s := fixture()
	s.Settings.Search = &search{Sources: []string{"bing"}, FreeSources: []string{}, Limit: 2}
	f, err := encode(s)
	if err != nil {
		t.Fatal(err)
	}
	b, err := archive(f)
	if err != nil {
		t.Fatal(err)
	}
	got, err := unpack(b)
	if err != nil || !reflect.DeepEqual(s, got) {
		t.Fatalf("round trip: %v", err)
	}
	again, err := archive(f)
	if err != nil || !bytes.Equal(again, b) {
		t.Fatal("unstable archive")
	}
	root := filepath.Join(t.TempDir(), "\u6362\u673a\u8d44\u6599", "\u8bbe\u5907\u7532")
	parent, name, err := stage(root, "owner", f)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	path := filepath.Join(name, "agents", agentID, "instructions.md")
	data, err := parent.ReadFile(path)
	if err != nil || string(data) != s.Agents[agentID].Instructions {
		t.Fatal("missing instruction")
	}
	if runtime.GOOS != "windows" {
		for path, mode := range map[string]os.FileMode{name: 0700, path: 0600} {
			info, err := parent.Stat(path)
			if err != nil || info.Mode().Perm() != mode {
				t.Fatalf("unsafe mode for %s", path)
			}
		}
	}
}

func TestBundleRejectsInvalidContent(t *testing.T) {
	s := fixture()
	f, err := encode(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"sk-example123", "ghp_example123", "AKIA1234567890ABCDEF", "-----BEGIN PRIVATE KEY-----", "Bearer opaque_token_value1234", "/Users/demo/private", "/home/demo/project", "C:\\Users\\demo", "api_key=example"} {
		a := s.Agents[agentID]
		a.Instructions = text
		s.Agents[agentID] = a
		if _, err := encode(s); !errors.Is(err, ErrSecret) || strings.Contains(err.Error(), text) {
			t.Error("sensitive instruction passed or was echoed")
		}
	}
	for _, body := range []string{"computer_id: extra", "generation_language: en\n---\n{}", "generation_language: en\ngeneration_language: en", "generation_language: &x en", "generation_language: [broken"} {
		changed := maps.Clone(f)
		changed["settings.yaml"] = []byte(body)
		changed["manifest.yaml"], err = yaml.Marshal(describe(fixture(), changed))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = decode(changed); err == nil {
			t.Fatal("unexpected YAML accepted")
		}
	}
	f["manifest.yaml"] = bytes.Replace(f["manifest.yaml"], []byte("format_version: 1"), []byte("format_version: 2"), 1)
	if _, err := decode(f); err == nil {
		t.Fatal("unsupported version accepted")
	}
	f["manifest.yaml"] = bytes.Replace(f["manifest.yaml"], []byte("format_version: 2"), []byte("format_version: 1"), 1)
	f["agents/"+agentID+"/instructions.md"] = []byte("tamper")
	if _, err := decode(f); err == nil {
		t.Fatal("checksum mismatch accepted")
	}
}

func TestBundleRejectsLinksAndAliases(t *testing.T) {
	f, err := encode(fixture())
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"settings.yaml", "Settings.yaml", "/settings.yaml", "C:/settings.yaml", "../settings.yaml", "agents/../settings.yaml", "agents\\..\\settings.yaml", "x", "caf\u00e9", "cafe\u0301"} {
		bad := maps.Clone(f)
		if path != "settings.yaml" {
			bad[path] = []byte("extra")
		}
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		for name, data := range bad {
			w, _ := z.Create(name)
			_, _ = w.Write(data)
		}
		if path == "settings.yaml" {
			_, _ = z.Create(path)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := unpack(buf.Bytes()); err == nil {
			t.Fatal("accepted invalid path")
		}
	}
	for _, mode := range []os.FileMode{os.ModeSymlink, os.ModeNamedPipe, 0600} {
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		for name, data := range f {
			h := zip.FileHeader{Name: name}
			if name == "settings.yaml" {
				h.SetMode(mode)
				if mode == 0600 {
					h.Extra = []byte{0x0d, 0, 1, 0, 'x'}
				}
			}
			w, _ := z.CreateHeader(&h)
			_, _ = w.Write(data)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := unpack(buf.Bytes()); err == nil {
			t.Fatal("accepted link metadata")
		}
	}
}

func TestPreviewProtectsLocalNamesAndSkipsMappedDefinitions(t *testing.T) {
	s := fixture()
	p := diff(s, destination{snapshot: empty(), MeName: "../DEMO"})
	if len(p.Conflicts) != 2 || p.LockedAutomations != 0 || len(p.OverwriteSettings) != 1 {
		t.Fatal(p.ConfigurationPlan)
	}
	p = diff(s, destination{snapshot: s})
	if p.Unchanged != 2 || len(p.OverwriteSettings) != 0 || len(p.Conflicts) != 0 {
		t.Fatal(p.ConfigurationPlan)
	}
}

func TestPortableFieldValidation(t *testing.T) {
	s := fixture()
	a := s.Agents[agentID]
	a.Instructions = "Use a bearer token for the request. Read /tmp/work and /var/log/"
	s.Agents[agentID] = a
	if _, err := encode(s); err != nil {
		t.Errorf("ordinary prose: %v", err)
	}
	for _, mutate := range []func(*snapshot){
		func(s *snapshot) {
			a := s.Agents[agentID]
			a.Follows, a.Provider, a.Model, a.Effort = false, "codex", "model", "hi.g"
			s.Agents[agentID] = a
		},
		func(s *snapshot) { s.Settings.Voice = &voice{Language: "en" + strings.Repeat("-abcdefg", 4)} },
		func(s *snapshot) { s.Settings.Search = &search{Sources: []string{"bing"}, Limit: 2} },
		func(s *snapshot) {
			s.Settings.Search = &search{Sources: []string{"bing", "bing"}, FreeSources: []string{}, Limit: 2}
		},
		func(s *snapshot) {
			s.Settings.Search = &search{Sources: []string{"bing"}, FreeSources: []string{"you", "you"}, Limit: 2}
		},
	} {
		s = fixture()
		mutate(&s)
		if !errors.Is(validate(s), ErrInvalid) {
			t.Error("invalid portable setting accepted")
		}
	}
}
