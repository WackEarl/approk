package sandbox

import (
	"os"
	"slices"
	"testing"
)

func TestResolveLimits(t *testing.T) {
	tests := []struct {
		name                     string
		processes, files, sizeMB int
		separateUser             bool
		want                     Limits
	}{
		{"defaults without a separate user", 0, 0, 0, false, Limits{Processes: 0, OpenFiles: DefaultOpenFiles}},
		{"defaults with a separate user", 0, 0, 0, true, Limits{Processes: DefaultProcesses, OpenFiles: DefaultOpenFiles}},
		{"explicit values", 10, 20, 30, true, Limits{Processes: 10, OpenFiles: 20, FileSizeMB: 30}},
		{"negative means no limit", -1, -1, -1, true, Limits{}},
		{"a process limit without a separate user is kept when set", 5, 0, 0, false, Limits{Processes: 5, OpenFiles: DefaultOpenFiles}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveLimits(tc.processes, tc.files, tc.sizeMB, tc.separateUser)
			if got != tc.want {
				t.Errorf("ResolveLimits(%d, %d, %d, %v) = %+v, want %+v", tc.processes, tc.files, tc.sizeMB, tc.separateUser, got, tc.want)
			}
		})
	}
}

func TestLimitsStringAndArgs(t *testing.T) {
	l := Limits{Processes: 5, OpenFiles: 6, FileSizeMB: 7}
	if got, want := l.String(), "processes 5, open files 6, file size 7 MB"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
	if got, want := (Limits{}).String(), "processes unlimited, open files unlimited, file size unlimited"; got != want {
		t.Errorf("zero String() = %q, want %q", got, want)
	}
	if got, want := l.args(), []string{"-nproc", "5", "-nofile", "6", "-fsize-mb", "7"}; !slices.Equal(got, want) {
		t.Errorf("args() = %q, want %q", got, want)
	}
	if got := (Limits{}).args(); len(got) != 0 {
		t.Errorf("zero args() = %q, want none", got)
	}
}

func TestSpecArgsAndReadDirs(t *testing.T) {
	s := Spec{Profile: Workdir, Network: NetAllow, Workdir: "/w", AllowUnconfined: true, Grace: 3e9,
		ReadPaths: []string{"/opt/x"}, Limits: Limits{OpenFiles: 9}}
	args := s.Args()
	for _, want := range []string{"-allow-unconfined", "-grace", "3s", "-nofile", "9", "-read", "/opt/x"} {
		if !slices.Contains(args, want) {
			t.Errorf("Args() = %q, want it to contain %q", args, want)
		}
	}
	dirs := s.ReadDirs()
	if !slices.Contains(dirs, "/usr") || !slices.Contains(dirs, "/opt/x") {
		t.Errorf("ReadDirs() = %q, want the system directories and /opt/x", dirs)
	}
	// ReadDirs must not hand out the shared slice.
	dirs[0] = "/changed"
	if SystemReadDirs[0] == "/changed" {
		t.Error("ReadDirs() returned the SystemReadDirs slice itself, so a caller can change it")
	}
}

func TestRunAsString(t *testing.T) {
	if got := (RunAs{}).String(); got != "same user as approk" {
		t.Errorf("zero RunAs String() = %q", got)
	}
	if got := (RunAs{UID: 1, GID: 2, Set: true}).String(); got != "1:2" {
		t.Errorf("RunAs String() = %q, want 1:2", got)
	}
}

func TestPathRules(t *testing.T) {
	dir, file := t.TempDir(), t.TempDir()+"/f"
	if err := writeFile(file); err != nil {
		t.Fatal(err)
	}
	if got := pathRules([]string{"/does/not/exist"}, false); len(got) != 0 {
		t.Errorf("a missing path produced %d rules, want none", len(got))
	}
	if got := pathRules([]string{dir}, false); len(got) != 1 {
		t.Errorf("one directory produced %d rules, want 1", len(got))
	}
	if got := pathRules([]string{dir, file}, true); len(got) != 2 {
		t.Errorf("a directory and a file produced %d rules, want 2 (one each)", len(got))
	}
}

func writeFile(path string) error { return os.WriteFile(path, []byte("x"), 0o600) }
