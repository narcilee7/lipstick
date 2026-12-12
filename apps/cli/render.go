package main

// Terminal presentation: how a fresh compose run looks on a terminal. Nothing
// here decides whether an action is allowed — that is the policy engine's job
// (ADR-0027). The terminal is only the escalation surface: when a request
// reaches it, a human answers.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/lipstick-dev/lipstick/compose"
	"github.com/lipstick-dev/lipstick/protocol"
)

// describe prints what a run would do: the files, the argv and the losses. It
// is the `doctor` half of the binder: a user can inspect an engine's projection
// without letting it touch anything.
func (r runner) describe(proj compose.Projection) error {
	fmt.Fprintf(r.Out, "harness:   %s\nworkspace: %s\nsnapshot:  %s\n", proj.Harness, proj.Workspace, proj.SnapshotDigest)
	if len(proj.Args) > 0 {
		fmt.Fprintf(r.Out, "args:      %s\n", strings.Join(proj.Args, " "))
	}
	if envs := proj.Definition.Environments; len(envs) > 0 {
		names := make([]string, 0, len(envs))
		for _, e := range envs {
			names = append(names, e.EffectiveName()+"("+e.Kind+")")
		}
		fmt.Fprintf(r.Out, "envs:      %s\n", strings.Join(names, ", "))
	}
	if proj.SandboxNotice != "" {
		fmt.Fprintf(r.Out, "%s\n", proj.SandboxNotice)
	}
	fmt.Fprintln(r.Out, "files:")
	for _, f := range proj.Files {
		fmt.Fprintf(r.Out, "  %s (%d bytes)\n", f.RelPath, len(f.Content))
	}
	if proj.Report.Empty() {
		fmt.Fprintln(r.Out, "losses:    none")
	} else {
		fmt.Fprintln(r.Out, proj.Report.String())
	}
	return nil
}

// pump renders the session's event stream until the turn completes.
// errInterrupted is reported when a signal stopped the turn. It is an error
// and not a quiet exit because the turn did not finish: a script that treats
// "killed" as success will do the wrong thing next.
var errInterrupted = errors.New("interrupted")

func (r runner) pump(ctx context.Context, sess *compose.Session) error {
	reader := bufio.NewReader(r.In)
	for {
		select {
		case <-ctx.Done():
			return r.stop(ctx, sess, reader)
		case ev, ok := <-sess.Events:
			if !ok {
				return nil
			}
			if stop, err := r.handleEvent(ctx, sess, reader, ev); stop {
				return err
			}
		}
	}
}

// stop is what Ctrl-C does now.
//
// Before this existed, cancelling the context returned immediately: the process
// exited, the engine was never told, the deferred Close never ran (so the turn
// was not captured into memory), and the session log ended wherever it happened
// to be — with no way to tell a killed turn from a running one.
func (r runner) stop(ctx context.Context, sess *compose.Session, reader *bufio.Reader) error {
	// Frames already in flight may include the end of the turn: a signal that
	// arrives while turn_completed is queued is a finished run, not a killed
	// one, and reporting failure would be a lie.
	for {
		select {
		case ev, ok := <-sess.Events:
			if !ok {
				return nil
			}
			if done, err := r.handleEvent(ctx, sess, reader, ev); done {
				return err
			}
		default:
			reason := "interrupted"
			if r.interrupted != nil {
				reason = r.interrupted()
			}
			if err := sess.Abort(context.Background(), reason); err != nil {
				fmt.Fprintf(r.Err, "stop: %v\n", err)
			}
			fmt.Fprintln(r.Err, "\n"+reason+"; the turn was stopped and the session recorded it.")
			return errInterrupted
		}
	}
}

// handleEvent renders one event. stop reports that the turn is over.
func (r runner) handleEvent(ctx context.Context, sess *compose.Session, reader *bufio.Reader, ev protocol.Event) (stop bool, err error) {
	switch ev.Type {
	case protocol.EventTextDelta:
		if p, ok := ev.Payload.(protocol.TextDeltaPayload); ok {
			fmt.Fprint(r.Out, p.Delta)
		}
	case protocol.EventThoughtDelta:
		// Reasoning streams are not part of the answer; keep the transcript
		// clean unless the terminal asks for them.
	case protocol.EventApprovalRequest:
		req, _ := protocol.PayloadAs[protocol.ApprovalRequestPayload](ev)
		// The policy engine may have decided without a human (rule or the
		// definition's mode). If the matching resolution is right behind the
		// request, asking would be a prompt for something already allowed.
		resolved, done, herr := r.awaitAutoDecision(ctx, sess, reader, req.ApprovalID)
		if done {
			return true, herr
		}
		if !resolved {
			r.answerApproval(ctx, sess, reader, req)
		}
	case protocol.EventTurnCompleted:
		fmt.Fprintln(r.Out)
		return true, nil
	case protocol.EventError:
		if p, ok := protocol.PayloadAs[protocol.ErrorPayload](ev); ok {
			return true, fmt.Errorf("run failed: %s", p.Message)
		}
		return true, errors.New("run failed")
	}
	return false, nil
}

// awaitAutoDecision gives a synchronous policy decision a brief window to
// arrive before a human is asked. Events read while waiting are rendered
// normally; only a resolution for this approval short-circuits the prompt.
func (r runner) awaitAutoDecision(ctx context.Context, sess *compose.Session, reader *bufio.Reader, approvalID string) (resolved, stop bool, err error) {
	timer := time.NewTimer(150 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false, true, ctx.Err()
		case <-timer.C:
			return false, false, nil
		case ev, ok := <-sess.Events:
			if !ok {
				return false, true, nil
			}
			if ev.Type == protocol.EventApprovalResolved {
				if p, ok := protocol.PayloadAs[protocol.ApprovalResolvedPayload](ev); ok && p.ApprovalID == approvalID {
					return true, false, nil
				}
			}
			if done, herr := r.handleEvent(ctx, sess, reader, ev); done {
				return false, true, herr
			}
		}
	}
}

// answerApproval asks the human and forwards the decision.
func (r runner) answerApproval(ctx context.Context, sess *compose.Session, reader *bufio.Reader, req protocol.ApprovalRequestPayload) {
	decision := askDecision(r.Err, reader, req)
	if err := sess.Resolve(ctx, req.ApprovalID, decision, "terminal"); err != nil {
		fmt.Fprintf(r.Err, "resolve approval: %v\n", err)
	}
}

// askDecision is the terminal's escalation prompt. It carries no policy: the
// engine or the human decides, never this function.
func askDecision(errw io.Writer, reader *bufio.Reader, req protocol.ApprovalRequestPayload) protocol.ApprovalDecision {
	fmt.Fprintf(errw, "\napproval required: %s\nallow? [y]es / [a]lways / [N]o: ", req.Title)
	line, _ := reader.ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return protocol.DecisionAllowOnce
	case "a", "always":
		return protocol.DecisionAllowSession
	default:
		return protocol.DecisionDeny
	}
}

func printSessionHint(w io.Writer, sessionID string) error {
	if sessionID == "" {
		return nil
	}
	_, err := fmt.Fprintf(w, "\nsession: %s\n", sessionID)
	return err
}
