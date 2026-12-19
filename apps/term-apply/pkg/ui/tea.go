package ui

import (
	tea "charm.land/bubbletea/v2"
	"charm.land/ssh"
	"github.com/nebulaworks/orion/apps/term-apply/pkg/applicant"
)

type TeaManager struct {
	Appmgr *applicant.ApplicantManager
}

func NewTeaManager(applicantManager *applicant.ApplicantManager) *TeaManager {
	return &TeaManager{
		Appmgr: applicantManager,
	}
}

// TeaHandler builds the Bubble Tea model for an interactive session. Sessions
// without a PTY are rejected by middleware before reaching this handler.
func (t *TeaManager) TeaHandler(s ssh.Session) (tea.Model, []tea.ProgramOption) {
	return InitialModel(t.Appmgr, s.User()), nil
}
