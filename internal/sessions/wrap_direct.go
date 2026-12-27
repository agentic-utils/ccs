package sessions

import (
	"errors"
	"fmt"
	"os"
)

// ClaudeHandover ties a direct report to the idle turn that answered the
// notice. It confers no authority to close the worker.
type ClaudeHandover struct {
	turn    graceful
	process CloseProcess
}

// Report re-reads just the reply to this notice, including every text block.
func (h ClaudeHandover) Report() (string, error) { return h.turn.claudeReport() }

// Check revalidates the exact session, idle period and file.
func (h ClaudeHandover) Check(name string) error {
	g := h.turn
	if err := h.process.check(g.pid); err != nil {
		return err
	}
	if err := g.checkIdle(name); err != nil {
		return err
	}
	if cur, err := os.Stat(g.path); err != nil || !sameWrapFile(g.end, cur) {
		return errors.New("Claude transcript changed after wrap-up")
	}
	return nil
}

// RequestClaudeHandover lets a verified Codex parent read a wrap-up during
// its own turn. A timeout or missing reply must never become a stop.
func RequestClaudeHandover(name, id string, process CloseProcess, parent HandoverParent, ready func() error) (ClaudeHandover, string, error) {
	var h ClaudeHandover
	if id == "" || process.PID <= 0 || process.Start == "" || ready == nil {
		return h, "", errors.New("missing handover identity")
	}
	check := func() error {
		if err := ready(); err != nil {
			return err
		}
		if p, err := ReceivingParent(name, id); err != nil || p != parent {
			return errors.New("receiving parent changed")
		}
		return process.check(process.PID)
	}
	notice := func(ref string) string {
		return fmt.Sprintf("Your parent %s has asked for a final report (notice %s). Stop at a safe point and start nothing new. %s In one short final reply here, describe completed work, remaining work and any resources still needed. Your parent will read that reply directly and must acknowledge it separately before closing this session. A timeout leaves it open.", parent.Name, ref, todosStep("", true))
	}
	_, g, err := waitForWrap(name, CloseOpts{ID: id, Process: process}, notice, check)
	if err != nil {
		return h, "", err
	}
	if g.exited {
		return h, "", errors.New("worker exited before handover")
	}
	h.turn, h.process = g, process
	answer, err := g.claudeReport()
	if err != nil {
		return h, "", err
	}
	return h, answer, h.Check(name)
}
