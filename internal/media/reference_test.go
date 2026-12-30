package media

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPersonalSnapshotNotebookBoundary(t *testing.T) {
	workspace, spool := t.TempDir(), t.TempDir()
	const diary = "我的东西/日记/草稿.md"
	const page = "0123456789abcdef/0001-开始-aabbccdd.md"
	for path, allow := range map[string]bool{
		diary: false,
		"我的东西/想给主人看的东西/成品.md":   true,
		"我的东西/想给主人看的东西/" + page: false,
		"我们的东西/" + page:         false,
		"我们的东西/共同计划/" + page:    false,
		"工作/项目/" + page:         false,
		"旅行日记.md":               true,
		"journal/私密/diary.png":  true,
		"旅行/我的东西/日记.md":         true,
		".env":                  false,
		"telegram.env":          false,
		"credentials.json":      false,
		".ssh/id_ed25519":       false,
		"state.sqlite3":         false,
		"我们的东西/成品.md":           true,
	} {
		target := filepath.Join(workspace, path)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("example"), 0600); err != nil {
			t.Fatal(err)
		}
		file, err := PersonalSnapshot(t.Context(), workspace, spool, path, "document", "")
		if (err == nil) != allow {
			t.Fatalf("path %q allowed=%v, error=%v", path, allow, err)
		}
		if allow {
			data, err := os.ReadFile(file.Path)
			if err != nil || string(data) != "example" || file.Name != filepath.Base(path) {
				t.Fatalf("incorrect snapshot for %q: %q, %q, %v", path, file.Name, data, err)
			}
		}
	}
	if _, err := PersonalSnapshot(t.Context(), workspace, spool, "旅行/../旅行日记.md", "document", ""); err == nil {
		t.Fatal("accepted parent traversal")
	}
	if err := os.Symlink(diary, filepath.Join(workspace, "alias")); err != nil {
		t.Fatal(err)
	}
	if _, err := PersonalSnapshot(t.Context(), workspace, spool, "alias", "document", ""); err == nil {
		t.Fatal("symlink bypassed notebook restriction")
	}
	if err := os.Link(filepath.Join(workspace, diary), filepath.Join(workspace, "copy")); err != nil {
		t.Fatal(err)
	}
	if _, err := PersonalSnapshot(t.Context(), workspace, spool, "copy", "document", ""); err == nil {
		t.Fatal("hard link bypassed notebook restriction")
	}
}
