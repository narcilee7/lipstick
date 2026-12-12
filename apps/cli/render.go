package main

// Terminal presentation: how a pipeline run looks on a terminal. Nothing here
// decides what runs; it only reads the run's event stream and answers approvals
// through the pipeline's session handle.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/apps/cli/internal/pipeline"
	"github.com/lipstick-dev/lipstick/protocol"
)

// describe prints what a run would do: the files, the argv and the losses. It
// is the `doctor` half of the binder: a user can inspect an engine's projection
// without letting it touch anything.
func (r runner) describe(proj pipeline.Projection) error {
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

// pump renders the session's event stream until the turn completes, answering
// approvals as they arrive.
func (r runner) pump(ctx context.Context, sess *pipeline.Session) error {
	reader := bufio.NewReader(r.In)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-sess.Events:
			if !ok {
				return nil
			}
			switch ev.Type {
			case protocol.EventTextDelta:
				if p, ok := ev.Payload.(protocol.TextDeltaPayload); ok {
					fmt.Fprint(r.Out, p.Delta)
				}
			case protocol.EventThoughtDelta:
				// Reasoning streams are not part of the answer; keep the
				// transcript clean unless the terminal asks for them.
			case protocol.EventApprovalRequest:
				req, _ := ev.Payload.(protocol.ApprovalRequestPayload)
				r.answerApproval(ctx, sess, reader, req)
			case protocol.EventTurnCompleted:
				fmt.Fprintln(r.Out)
				return nil
			case protocol.EventError:
				if p, ok := ev.Payload.(protocol.ErrorPayload); ok {
					return fmt.Errorf("run failed: %s", p.Message)
				}
				return errors.New("run failed")
			}
		}
	}
}

// answerApproval applies the definition's boundary and asks the human otherwise.
func (r runner) answerApproval(ctx context.Context, sess *pipeline.Session, reader *bufio.Reader, req protocol.ApprovalRequestPayload) {
	decision := decide(sess.Definition.ApprovalsMode(), r.Err, reader, req)
	if err := sess.Resolve(ctx, req.ApprovalID, decision, "terminal"); err != nil {
		fmt.Fprintf(r.Err, "resolve approval: %v\n", err)
	}
}

// decide is the terminal's approval policy, split out so it can be tested
// without a live session.
func decide(mode agent.ApprovalsMode, errw io.Writer, reader *bufio.Reader, req protocol.ApprovalRequestPayload) protocol.ApprovalDecision {
	switch mode {
	case agent.ApprovalsAllow:
		return protocol.DecisionAllowOnce
	case agent.ApprovalsDeny:
		return protocol.DecisionDeny
	}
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
