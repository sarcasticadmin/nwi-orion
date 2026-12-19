package transfer

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/pkg/sftp"
)

var minimalPDF = []byte("%PDF-1.4\n1 0 obj<<>>endobj\ntrailer<<>>\n%%EOF\n")

type fakeStore struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func (f *fakeStore) upload(localFile, key string) error {
	b, err := os.ReadFile(localFile)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[key] = b
	return nil
}

// newTestClient wires an sftp client to resumeFS over in-memory pipes.
func newTestClient(t *testing.T) (*sftp.Client, *fakeStore, *bytes.Buffer, string) {
	t.Helper()
	dir := t.TempDir()
	store := &fakeStore{objects: map[string][]byte{}}
	h := &SFTPHandler{stagingDir: dir, resumePrefix: "resumes", upload: store.upload,
		status: func(string, string) string { return "status" }}
	stderr := &bytes.Buffer{}
	fs := &resumeFS{h: h, user: "octocat", stderr: stderr}

	cr, sw := io.Pipe()
	sr, cw := io.Pipe()
	srv := sftp.NewRequestServer(pipeRWC{sr, sw}, sftp.Handlers{FileGet: fs, FilePut: fs, FileCmd: fs, FileList: fs})
	go func() { _ = srv.Serve() }()

	c, err := sftp.NewClientPipe(cr, cw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		srv.Close()
		c.Close()
	})
	return c, store, stderr, dir
}

type pipeRWC struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func (p pipeRWC) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p pipeRWC) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p pipeRWC) Close() error {
	p.r.Close()
	return p.w.Close()
}

func put(c *sftp.Client, name string, data []byte) error {
	f, err := c.Create(name)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func assertStagingEmpty(t *testing.T, dir string) {
	t.Helper()
	left, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(left) != 0 {
		t.Errorf("staging files left behind: %v", left)
	}
}

func TestSFTPUploadPDF(t *testing.T) {
	c, store, stderr, dir := newTestClient(t)

	if err := put(c, "my resume.pdf", minimalPDF); err != nil {
		t.Fatalf("upload failed: %v", err)
	}
	got, ok := store.objects["resumes/octocat-resume.pdf"]
	if !ok || !bytes.Equal(got, minimalPDF) {
		t.Fatalf("resume not stored under the user's key: %v", store.objects)
	}
	if !strings.Contains(stderr.String(), "Resume received") {
		t.Errorf("expected a confirmation on stderr, got %q", stderr.String())
	}
	assertStagingEmpty(t, dir)
}

func TestSFTPRejectsNonPDF(t *testing.T) {
	c, store, stderr, dir := newTestClient(t)

	if err := put(c, "resume.pdf", []byte("just some text")); err == nil {
		t.Fatal("expected non-PDF upload to fail")
	}
	if len(store.objects) != 0 {
		t.Fatalf("non-PDF was stored: %v", store.objects)
	}
	if !strings.Contains(stderr.String(), errNotPDF.Error()) {
		t.Errorf("expected PDF error on stderr, got %q", stderr.String())
	}
	assertStagingEmpty(t, dir)
}

func TestSFTPRejectsTooLarge(t *testing.T) {
	c, store, _, dir := newTestClient(t)

	big := append(append([]byte{}, minimalPDF...), make([]byte, MaxResumeBytes)...)
	if err := put(c, "resume.pdf", big); err == nil {
		t.Fatal("expected oversized upload to fail")
	}
	if len(store.objects) != 0 {
		t.Fatalf("oversized file was stored")
	}
	assertStagingEmpty(t, dir)
}

func TestSFTPReadOnlyOperationsDenied(t *testing.T) {
	c, _, _, _ := newTestClient(t)

	if _, err := c.Open("/anything.pdf"); err == nil {
		t.Error("download should be refused")
	}
	if err := c.Remove("/anything.pdf"); err == nil {
		t.Error("remove should be refused")
	}
	if err := c.Mkdir("/dir"); err == nil {
		t.Error("mkdir should be refused")
	}
	if err := c.Rename("/a", "/b"); err == nil {
		t.Error("rename should be refused")
	}
	if _, err := c.Create("/sub/dir/resume.pdf"); err == nil {
		t.Error("upload outside the root should be refused")
	}
}

func TestSFTPRootLooksLikeEmptyDir(t *testing.T) {
	c, _, _, _ := newTestClient(t)

	// scp/sftp stat the destination to decide whether it is a directory.
	fi, err := c.Stat(".")
	if err != nil || !fi.IsDir() {
		t.Fatalf("root should stat as a directory: %v %v", fi, err)
	}
	entries, err := c.ReadDir("/")
	if err != nil || len(entries) != 0 {
		t.Fatalf("root should list empty: %v %v", entries, err)
	}
	if _, err := c.Stat("/resume.pdf"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("files should not exist: %v", err)
	}
}
