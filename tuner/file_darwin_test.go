package tuner

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestFileRejectsDirectoryACLGrant(t *testing.T) {
	shared := t.TempDir()
	private := filepath.Join(shared, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("/bin/chmod", "+a", "everyone allow delete_child", shared).CombinedOutput(); err != nil {
		t.Fatalf("setting test ACL: %v: %s", err, output)
	}
	if _, err := NewFile(filepath.Join(private, "stats.json")); err == nil {
		t.Fatal("accepted a private directory below a parent with an extended write grant")
	}
}

func TestFileRejectsPrivateDataACLGrant(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "stats.json")
	if err := os.WriteFile(path, []byte("[]"), 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("/bin/chmod", "+a", "everyone allow read", path).CombinedOutput(); err != nil {
		t.Fatalf("setting test ACL: %v: %s", err, output)
	}
	if _, err := NewFile(path); err == nil {
		t.Fatal("accepted a statistics file with an extended read grant")
	}
}
