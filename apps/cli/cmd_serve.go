package main

// The daemon surface. It is the same pipeline as `run`/`tui`, driven from the
// gateway instead of a terminal: inbound IM messages become turns, the
// session's events become replies and approval prompts.

import (
	"errors"
	"fmt"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/lipstick-dev/lipstick/apps/cli/internal/pipeline"
	"github.com/lipstick-dev/lipstick/apps/cli/internal/serve"
	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/channel/feishu"
	"github.com/lipstick-dev/lipstick/channel/telegram"
)

func newServeCmd() *cobra.Command {
	var (
		agentDir    string
		harnessName string
		binary      string
		stateDir    string
		workspace   string
		telegramTok string
		feishuID    string
		feishuSec   string
		owner       string
		approvalTTL time.Duration
		dreamEvery  time.Duration
		httpAddr    string
		httpToken   string
	)
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run an agent as a daemon reachable from IM",
		Long: "Opens one session per conversation and serves it through the gateway: inbound\n" +
			"messages become turns, agent answers and approval requests go out on the same\n" +
			"channel, and approval replies (buttons or /approve grammar) resolve the run.\n\n" +
			"Pairing is required: unknown identities are denied and produce a code the\n" +
			"operator relays to the owner. --owner pre-binds the owner's handle so the first\n" +
			"pairing can be approved.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			channelList, err := buildChannels(telegramTok, feishuID, feishuSec)
			if err != nil {
				return err
			}
			if len(channelList) == 0 {
				return errors.New("at least one channel is required (--telegram-token or --feishu-app-id/--feishu-app-secret)")
			}
			ownerID, err := parseOwner(owner)
			if err != nil {
				return err
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			return serve.Run(ctx, serve.Config{
				Options: pipeline.Options{
					AgentDir:  agentDir,
					Harness:   harnessName,
					Binary:    binary,
					StateDir:  stateDir,
					Workspace: workspace,
					Version:   version,
				},
				Channels:        channelList,
				OwnerIdentity:   ownerID,
				ApprovalTimeout: approvalTTL,
				DreamEvery:      dreamEvery,
				HTTPAddr:        httpAddr,
				HTTPToken:       httpToken,
				Notify:          cmd.ErrOrStderr(),
			})
		},
	}
	cmd.Flags().StringVar(&agentDir, "agent", "", "agent definition directory (required)")
	cmd.Flags().StringVar(&harnessName, "harness", "", "override the definition's harness")
	cmd.Flags().StringVar(&binary, "binary", "", "harness binary path")
	cmd.Flags().StringVar(&stateDir, "state", "", "state directory (default $LIPSTICK_STATE or ~/.lipstick)")
	cmd.Flags().StringVar(&workspace, "workspace", "", "override the workspace directory")
	cmd.Flags().StringVar(&telegramTok, "telegram-token", "", "Telegram bot token")
	cmd.Flags().StringVar(&feishuID, "feishu-app-id", "", "Feishu app id")
	cmd.Flags().StringVar(&feishuSec, "feishu-app-secret", "", "Feishu app secret")
	cmd.Flags().StringVar(&owner, "owner", "", "owner handle to pre-bind, e.g. telegram:12345 or feishu:ou_xxx")
	cmd.Flags().DurationVar(&approvalTTL, "approval-timeout", 10*time.Minute, "how long an approval may sit unanswered")
	cmd.Flags().DurationVar(&dreamEvery, "dream-every", 0, "consolidate memory on this interval (0 disables)")
	cmd.Flags().StringVar(&httpAddr, "http-addr", "", "serve the HTTP/SSE face on this address (e.g. 127.0.0.1:7777)")
	cmd.Flags().StringVar(&httpToken, "http-token", "", "bearer token for the HTTP face; required beyond loopback")
	_ = cmd.MarkFlagRequired("agent")
	return cmd
}

func buildChannels(telegramToken, feishuAppID, feishuAppSecret string) ([]channel.Channel, error) {
	var out []channel.Channel
	if telegramToken != "" {
		ch, err := telegram.New(telegram.Options{Token: telegramToken})
		if err != nil {
			return nil, fmt.Errorf("telegram: %w", err)
		}
		out = append(out, ch)
	}
	if feishuAppID != "" || feishuAppSecret != "" {
		if feishuAppID == "" || feishuAppSecret == "" {
			return nil, errors.New("feishu needs both --feishu-app-id and --feishu-app-secret")
		}
		ch, err := feishu.New(feishu.Options{AppID: feishuAppID, AppSecret: feishuAppSecret})
		if err != nil {
			return nil, fmt.Errorf("feishu: %w", err)
		}
		out = append(out, ch)
	}
	return out, nil
}

// parseOwner accepts "<channel>:<user>", where the channel is a known adapter
// name. Empty means no bootstrap owner.
func parseOwner(s string) (channel.Identity, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return channel.Identity{}, nil
	}
	parts := strings.SplitN(s, ":", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return channel.Identity{}, fmt.Errorf("--owner must be <channel>:<user> (got %q)", s)
	}
	switch parts[0] {
	case channel.NameTelegram, channel.NameFeishu, channel.NameTerminal:
	default:
		return channel.Identity{}, fmt.Errorf("--owner channel %q is not a known channel", parts[0])
	}
	return channel.Identity{Channel: parts[0], User: parts[1]}, nil
}
