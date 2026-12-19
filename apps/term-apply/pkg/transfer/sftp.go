package transfer

// SFTP subsystem used by applicants to upload their resume.
//
// The server exposes a single, empty, virtual directory. Applicants may write
// one file of any name into it (e.g. `sftp user@host <<< 'put resume.pdf'` or,
// with OpenSSH 9+, `scp resume.pdf user@host:`); whatever they upload is
// stored as "<github user>-resume.pdf". Reading, listing existing files,
// renaming, deleting and creating directories are all refused.

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path"
	"path/filepath"
	"sync"
	"time"

	"charm.land/ssh"
	"github.com/gabriel-vasile/mimetype"
	"github.com/nebulaworks/orion/apps/term-apply/pkg/s3file"
	"github.com/pkg/sftp"
)

// MaxResumeBytes is the largest resume we accept (10MB).
const MaxResumeBytes = 10 * 1024 * 1024

var (
	errTooLarge = fmt.Errorf("provided file is too large: maximum size is %dMB", MaxResumeBytes/1024/1024)
	errNotPDF   = errors.New("provided file failed PDF validity check")
)

// SFTPHandler serves the "sftp" SSH subsystem.
type SFTPHandler struct {
	stagingDir   string
	bucket       string
	resumePrefix string

	// upload pushes a validated resume to its final destination. It is a
	// field so tests can replace the S3 upload.
	upload func(localFile, key string) error
	// status describes the last stored resume, for error messages.
	status func(key, user string) string
}

// NewSFTPHandler returns a handler that stages uploads in stagingDir before
// copying them to s3://bucket/resumePrefix/<user>-resume.pdf.
func NewSFTPHandler(stagingDir, bucket, resumePrefix string) *SFTPHandler {
	info, err := os.Stat(stagingDir)
	if os.IsNotExist(err) {
		log.Fatal(stagingDir + " doesn't exist")
	}
	if err != nil {
		log.Fatalf("cannot stat %s: %v", stagingDir, err)
	}
	if !info.IsDir() {
		log.Fatal(stagingDir + " is not a directory")
	}
	h := &SFTPHandler{
		stagingDir:   filepath.Clean(stagingDir),
		bucket:       bucket,
		resumePrefix: resumePrefix,
	}
	h.upload = func(localFile, key string) error {
		return s3file.CopyToS3(h.bucket, localFile, key)
	}
	h.status = func(key, user string) string {
		return lastResumeStatus(h.bucket, key, user)
	}
	return h
}

// Handle is an ssh.SubsystemHandler.
func (h *SFTPHandler) Handle(s ssh.Session) {
	user := s.User()
	log.Printf("sftp: session started for %s from %s", user, s.RemoteAddr())

	fs := &resumeFS{h: h, user: user, stderr: s.Stderr()}
	srv := sftp.NewRequestServer(s, sftp.Handlers{
		FileGet:  fs,
		FilePut:  fs,
		FileCmd:  fs,
		FileList: fs,
	})
	exitCode := 0
	if err := srv.Serve(); err != nil && !errors.Is(err, io.EOF) {
		log.Printf("sftp: session for %s ended with error: %v", user, err)
		exitCode = 1
	}
	// Report an exit status, which also closes the channel. Don't call
	// srv.Close() first: it closes the channel and the status would be lost,
	// making scp exit non-zero even after a successful upload.
	if err := s.Exit(exitCode); err != nil {
		log.Printf("sftp: failed to send exit status to %s: %v", user, err)
	}
	log.Printf("sftp: session ended for %s", user)
}

func (h *SFTPHandler) resumeKey(user string) string {
	return fmt.Sprintf("%s/%s-resume.pdf", h.resumePrefix, user)
}

// resumeFS implements sftp.Handlers for one SSH session.
type resumeFS struct {
	h      *SFTPHandler
	user   string
	stderr io.Writer
}

// Fileread refuses all downloads.
func (fs *resumeFS) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	log.Printf("sftp: %s denied read of %q", fs.user, r.Filepath)
	return nil, sftp.ErrSSHFxPermissionDenied
}

// Filewrite accepts an upload of any name and stages it in a private
// temporary file. Validation and the S3 upload happen on Close.
func (fs *resumeFS) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	if path.Dir(path.Clean(r.Filepath)) != "/" {
		return nil, sftp.ErrSSHFxPermissionDenied
	}
	tmp, err := os.CreateTemp(fs.h.stagingDir, fs.user+"-upload-*")
	if err != nil {
		log.Printf("sftp: cannot create staging file for %s: %v", fs.user, err)
		return nil, sftp.ErrSSHFxFailure
	}
	log.Printf("sftp: %s started upload of %q", fs.user, r.Filepath)
	return &resumeUpload{fs: fs, name: r.Filepath, file: tmp}, nil
}

// Filecmd refuses every command except Setstat, which clients send to
// preserve times or modes and which we can safely ignore.
func (fs *resumeFS) Filecmd(r *sftp.Request) error {
	if r.Method == "Setstat" {
		return nil
	}
	log.Printf("sftp: %s denied %s on %q", fs.user, r.Method, r.Filepath)
	return sftp.ErrSSHFxPermissionDenied
}

// Filelist presents an empty root directory. Nothing else exists, so clients
// treat their target path as a new file.
func (fs *resumeFS) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	isRoot := path.Clean(r.Filepath) == "/"
	switch r.Method {
	case "List":
		if !isRoot {
			return nil, os.ErrNotExist
		}
		return listerAt(nil), nil
	case "Stat":
		if !isRoot {
			return nil, os.ErrNotExist
		}
		return listerAt{rootInfo{}}, nil
	default:
		return nil, sftp.ErrSSHFxOpUnsupported
	}
}

type listerAt []os.FileInfo

func (l listerAt) ListAt(out []os.FileInfo, offset int64) (int, error) {
	if offset >= int64(len(l)) {
		return 0, io.EOF
	}
	n := copy(out, l[offset:])
	if n < len(out) {
		return n, io.EOF
	}
	return n, nil
}

type rootInfo struct{}

func (rootInfo) Name() string       { return "/" }
func (rootInfo) Size() int64        { return 0 }
func (rootInfo) Mode() os.FileMode  { return os.ModeDir | 0o755 }
func (rootInfo) ModTime() time.Time { return time.Time{} }
func (rootInfo) IsDir() bool        { return true }
func (rootInfo) Sys() any           { return nil }

// resumeUpload is the io.WriterAt for one upload. It enforces the size limit
// while writing, then validates and publishes the file on Close.
type resumeUpload struct {
	fs   *resumeFS
	name string

	mu       sync.Mutex
	file     *os.File
	failed   error
	finished bool
}

func (u *resumeUpload) WriteAt(p []byte, off int64) (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.failed != nil {
		return 0, u.failed
	}
	if off < 0 || off+int64(len(p)) > MaxResumeBytes {
		u.failed = errTooLarge
		return 0, u.failed
	}
	return u.file.WriteAt(p, off)
}

// TransferError is called by pkg/sftp when the session dies with the file
// still open. The partial upload must not be published.
func (u *resumeUpload) TransferError(err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.failed == nil {
		u.failed = fmt.Errorf("transfer interrupted: %w", err)
	}
}

func (u *resumeUpload) Close() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.finished {
		return nil
	}
	u.finished = true

	tmpName := u.file.Name()
	defer func() {
		if err := os.Remove(tmpName); err != nil && !os.IsNotExist(err) {
			log.Printf("sftp: failed to delete staging file %s: %v", tmpName, err)
		}
	}()
	if err := u.file.Close(); err != nil && u.failed == nil {
		u.failed = err
	}

	user := u.fs.user
	key := u.fs.h.resumeKey(user)

	if err := u.publish(tmpName, key); err != nil {
		log.Printf("sftp: upload of %q by %s rejected: %v", u.name, user, err)
		u.tell("Upload rejected: %v\r\n%s\r\n", err, u.fs.h.status(key, user))
		return err
	}
	log.Printf("sftp: stored resume for %s at %s", user, key)
	u.tell("Resume received, thank you!\r\n")
	return nil
}

func (u *resumeUpload) publish(tmpName, key string) error {
	if u.failed != nil {
		return u.failed
	}
	mtype, err := mimetype.DetectFile(tmpName)
	if err != nil {
		log.Printf("sftp: error checking pdf validity: %v", err)
		return errors.New("error occurred while checking pdf validity")
	}
	if !mtype.Is("application/pdf") && !mtype.Is("application/x-pdf") {
		return errNotPDF
	}
	if err := u.fs.h.upload(tmpName, key); err != nil {
		log.Printf("sftp: error writing %s to s3: %v", key, err)
		return errors.New("failed to store resume, please try again later")
	}
	return nil
}

// tell writes a message to the client's terminal: OpenSSH sftp and scp show
// the server's stderr, while SFTP status messages are mostly hidden.
func (u *resumeUpload) tell(format string, a ...any) {
	if u.fs.stderr != nil {
		fmt.Fprintf(u.fs.stderr, format, a...)
	}
}

func lastResumeStatus(bucket, key, user string) string {
	if s3file.S3keyExists(bucket, key) {
		return fmt.Sprintf("Last valid upload by user %s on %s", user, s3file.S3keyLastModified(bucket, key))
	}
	return fmt.Sprintf("No valid file has been uploaded by user %s", user)
}
