package main

// Session inspection is a read-only surface: load a definition for its name,
// open the state database, print. It shares the state layout with the run
// pipeline through the root state package instead of re-deriving paths.

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/lipstick-dev/lipstick/agentfile"
	"github.com/lipstick-dev/lipstick/protocol"
	"github.com/lipstick-dev/lipstick/state"
)

func newSessionsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sessions",
		Short: "Inspect recorded sessions",
	}
	cmd.AddCommand(newSessionsListCmd(), newSessionsShowCmd())
	return cmd
}

func newSessionsListCmd() *cobra.Command {
	var agentDir, stateDir string
	cmd := &cobra.Command{
		Use:   "ls",
		Short: "List sessions for an agent",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			def, err := agentfile.Load(agentDir)
			if err != nil {
				return err
			}
			db, err := state.Open(stateDir)
			if err != nil {
				return err
			}
			defer func() { _ = db.Close() }()

			sessions, err := db.Store().Sessions().ListByInstance(cmd.Context(), def.Name)
			if err != nil {
				return err
			}
			for _, s := range sessions {
				fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\n", s.ID, s.Model, s.UpdatedAt.Format(time.RFC3339))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&agentDir, "agent", "", "agent definition directory (required)")
	cmd.Flags().StringVar(&stateDir, "state", "", "state directory")
	_ = cmd.MarkFlagRequired("agent")
	return cmd
}

func newSessionsShowCmd() *cobra.Command {
	var stateDir string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show <session-id>",
		Short: "Replay a session's durable events",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			db, err := state.Open(stateDir)
			if err != nil {
				return err
			}
			defer func() { _ = db.Close() }()

			events, err := db.EventLog().Read(cmd.Context(), args[0], 0, 0)
			if err != nil {
				return err
			}
			if len(events) == 0 {
				return fmt.Errorf("session %s has no durable events", args[0])
			}
			for _, ev := range events {
				if asJSON {
					data, err := json.Marshal(ev)
					if err != nil {
						return err
					}
					fmt.Fprintln(cmd.OutOrStdout(), string(data))
					continue
				}
				seq := int64(0)
				if ev.Seq != nil {
					seq = *ev.Seq
				}
				fmt.Fprintf(cmd.OutOrStdout(), "#%d %s %s\n", seq, ev.Type, summarize(ev))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&stateDir, "state", "", "state directory")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print raw events as JSON")
	return cmd
}

// summarize renders one event for humans.
func summarize(ev protocol.Event) string {
	switch p := ev.Payload.(type) {
	case *protocol.TextDeltaPayload:
		return p.Delta
	case *protocol.SystemInitPayload:
		return fmt.Sprintf("harness=%s version=%s model=%s", p.Harness, p.HarnessVersion, p.Model)
	case *protocol.ContextPayload:
		return fmt.Sprintf("sources=%v bytes=%d dropped=%v truncated=%v", p.Sources, p.Bytes, p.Dropped, p.Truncated)
	case *protocol.AgentMessagePayload:
		return p.Text
	case *protocol.ToolCallPayload:
		// A replay has to show what the agent did, not only what it said.
		// The call id is dropped from the line: it is in --json, and it makes
		// a column of noise here.
		detail := string(p.Status)
		switch {
		case p.Result != "":
			detail += " " + oneLine(p.Result, 120)
		case p.Error != "":
			detail += " " + oneLine(p.Error, 120)
		case len(p.Args) > 0:
			detail += " " + oneLine(string(p.Args), 120)
		}
		return p.Name + " " + detail
	case *protocol.UsagePayload:
		line := fmt.Sprintf("in=%d out=%d", p.InputTokens, p.OutputTokens)
		if p.CacheRead != 0 || p.CacheWrite != 0 {
			line += fmt.Sprintf(" cache=%d/%d", p.CacheRead, p.CacheWrite)
		}
		if p.CostUSD != 0 {
			line += fmt.Sprintf(" cost=$%.4f", p.CostUSD)
		}
		return line
	case *protocol.SessionStatePayload:
		return string(p.Kind)
	case *protocol.AuditPayload:
		return p.Kind + " " + p.Outcome + " " + p.Detail
	case *protocol.TurnCompletedPayload:
		return "stop=" + p.StopReason
	case *protocol.ApprovalRequestPayload:
		return p.ApprovalID + " " + p.Title
	case *protocol.ApprovalResolvedPayload:
		return p.ApprovalID + " " + string(p.Decision)
	case *protocol.ErrorPayload:
		return p.Message
	default:
		return ""
	}
}

// oneLine keeps a replay readable: tool output is multi-line and unbounded, and
// a single call would otherwise flood the whole session listing.
func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(strings.ReplaceAll(s, "\n", " ")), " ")
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}
