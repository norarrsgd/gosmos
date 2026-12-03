package tuner

import (
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestFileWindowsRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stats.json")
	f, err := NewFile(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for range 2 {
		if err := f.Record(t.Context(), Sample{Hash: "q", Timestamp: now}); err != nil {
			t.Fatal(err)
		}
	}
	reopened, err := NewFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := reopened.Samples(t.Context(), "q", now.Add(-time.Hour))
	if err != nil || len(rows) != 2 {
		t.Fatalf("reopened history: %v, %v", rows, err)
	}
}

func TestFileWindowsRejectsSharedDirectory(t *testing.T) {
	dir := t.TempDir()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" +
		user.User.Sid.String() + ")(A;;DC;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFile(filepath.Join(dir, "stats.json")); err == nil {
		t.Fatal("accepted a directory with a public delete-child grant")
	}
}
