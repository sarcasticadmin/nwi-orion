package server

import (
	"context"
	"fmt"
	"log"
	"time"

	"charm.land/ssh"
	"charm.land/wish/v2"
	"charm.land/wish/v2/bubbletea"
	"charm.land/wish/v2/logging"
	"github.com/nebulaworks/orion/apps/term-apply/pkg/applicant"
	"github.com/nebulaworks/orion/apps/term-apply/pkg/auth"
	"github.com/nebulaworks/orion/apps/term-apply/pkg/ssmfile"
	"github.com/nebulaworks/orion/apps/term-apply/pkg/transfer"
	"github.com/nebulaworks/orion/apps/term-apply/pkg/ui"
)

type Server struct {
	ws   *ssh.Server
	host string
	port int
}

func NewServer(c Config) (*Server, error) {
	am, err := applicant.NewApplicantManager(c.s3Bucket, c.s3ResumePrefix, c.dynamodbTable, c.dynamodbIndex)
	if err != nil {
		return nil, err
	}
	tm := ui.NewTeaManager(am)

	if c.ssmHostKeyParam != "" {
		err = ssmfile.GetParamFromSSM(c.ssmHostKeyParam, c.hostKeyPath)
		if err != nil {
			return nil, err
		}
	} else {
		log.Printf("No SSM Parameter given, using local file for SSH Host Key")
	}

	const SECONDS_FIVE_MINUTES = 300
	ws, err := wish.NewServer(
		wish.WithPublicKeyAuth(auth.PkHandler),
		wish.WithAddress(fmt.Sprintf("%s:%d", c.host, c.port)),
		wish.WithHostKeyPath(c.hostKeyPath),
		wish.WithMaxTimeout(time.Second*time.Duration(SECONDS_FIVE_MINUTES)),
		// Resumes are uploaded over SFTP. Modern OpenSSH `scp` also uses
		// the SFTP protocol, so `scp resume.pdf user@host:` keeps working.
		wish.WithSubsystem("sftp", transfer.NewSFTPHandler(c.resumeTmpDir, c.s3Bucket, c.s3ResumePrefix).Handle),
		// Middleware runs from last to first: logging wraps everything.
		wish.WithMiddleware(
			bubbletea.Middleware(tm.TeaHandler),
			requirePty(),
			logging.Middleware(),
		),
	)
	if err != nil {
		return &Server{}, err
	}
	return &Server{
		ws:   ws,
		host: c.host,
		port: c.port,
	}, nil
}

func (s *Server) Start() {
	log.Printf("Starting SSH server on %s:%d", s.host, s.port)
	go func() {
		if err := s.ws.ListenAndServe(); err != nil {
			log.Printf("Server failed: %v", err)
			log.Fatal("exiting...")
		}
	}()
}

func (s *Server) Stop(ctx context.Context) {
	log.Println("Stopping SSH server")
	if err := s.ws.Shutdown(ctx); err != nil {
		log.Printf("Server failed to stop %v", err)
		log.Fatal("exiting...")
	}
}

// requirePty turns away sessions without a terminal, such as the legacy SCP
// protocol (`scp -O`) or one-off commands, with a pointer to SFTP.
func requirePty() wish.Middleware {
	return func(next ssh.Handler) ssh.Handler {
		return func(s ssh.Session) {
			if _, _, active := s.Pty(); !active {
				log.Printf("rejecting non-interactive session for %s: command %q", s.User(), s.RawCommand())
				wish.Println(s, "This server needs an interactive terminal (ssh -t).")
				wish.Println(s, "To upload your resume, use SFTP, e.g.: scp resume.pdf "+s.User()+"@<host>:")
				_ = s.Exit(1)
				return
			}
			next(s)
		}
	}
}
