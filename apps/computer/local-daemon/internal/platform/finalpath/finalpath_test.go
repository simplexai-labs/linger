package finalpath

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveReturnsCanonicalDirectory(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "sub")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := Resolve(nested)
	if err != nil {
		t.Fatalf("Resolve(%q): %v", nested, err)
	}
	want, err := filepath.EvalSymlinks(nested)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("Resolve(%q) = %q, want %q", nested, got, want)
	}
}

func TestTrimWindowsExtendedPrefix(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "extended_drive_backslash",
			input: `\\?\C:\Users\Alice\tasks\`,
			want:  `C:\Users\Alice\tasks\`,
		},
		{
			name:  "device_drive_backslash",
			input: `\\.\D:\work\task-1`,
			want:  `D:\work\task-1`,
		},
		{
			name:  "extended_drive_forward_slash_tail",
			input: `\\?\C:/Users/Alice/tasks`,
			want:  `C:/Users/Alice/tasks`,
		},
		{
			name:  "forward_slash_extended_drive",
			input: `//?/C:/Users/Alice/tasks`,
			want:  `C:/Users/Alice/tasks`,
		},
		{
			name:  "forward_slash_device_drive",
			input: `//./C:/Users/Alice/tasks`,
			want:  `C:/Users/Alice/tasks`,
		},
		{
			name:  "extended_drive_root",
			input: `\\?\C:\`,
			want:  `C:\`,
		},
		{
			name:  "extended_unc_backslash",
			input: `\\?\UNC\Server\Share\tasks`,
			want:  `\\Server\Share\tasks`,
		},
		{
			name:  "device_unc_lowercase",
			input: `\\.\unc\Server\Share\tasks`,
			want:  `\\Server\Share\tasks`,
		},
		{
			name:  "forward_slash_extended_unc",
			input: `//?/UNC/Server/Share/tasks`,
			want:  `//Server/Share/tasks`,
		},
		{
			name:  "volume_guid_unchanged",
			input: `\\?\Volume{01234567-89ab-cdef-0123-456789abcdef}\tasks`,
			want:  `\\?\Volume{01234567-89ab-cdef-0123-456789abcdef}\tasks`,
		},
		{
			name:  "named_pipe_unchanged",
			input: `\\.\pipe\linger-control`,
			want:  `\\.\pipe\linger-control`,
		},
		{
			name:  "drive_without_separator_unchanged",
			input: `\\?\C:`,
			want:  `\\?\C:`,
		},
		{
			name:  "ordinary_windows_path_unchanged",
			input: `C:\Users\Alice\tasks`,
			want:  `C:\Users\Alice\tasks`,
		},
		{
			name:  "posix_path_unchanged",
			input: `/tmp/alice/tasks`,
			want:  `/tmp/alice/tasks`,
		},
		{
			name:  "empty_unchanged",
			input: "",
			want:  "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := TrimWindowsExtendedPrefix(tc.input); got != tc.want {
				t.Fatalf("TrimWindowsExtendedPrefix(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}
