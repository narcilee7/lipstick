package main

// The daemon surface. It is the same pipeline as `run`/`tui`, driven from the
// gateway instead of a terminal: inbound IM messages become turns, the
// session's events become replies and approval prompts.

import (
	"context"
	"errors"
	"fmt"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/lipstick-dev/lipstick/apps/cli/internal/serve"
	"github.com/lipstick-dev/lipstick/channel"
	"github.com/lipstick-dev/lipstick/channel/feishu"
	"github.com/lipstick-dev/lipstick/channel/slack"
	"github.com/lipstick-dev/lipstick/channel/telegram"
	"github.com/lipstick-dev/lipstick/compose"
	"github.com/lipstick-dev/lipstick/credential"
)

func newServeCmd() *cobra.Command {
	var (
		agentDirs   []string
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
		slackBot    string
		slackApp    string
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
			if len(agentDirs) == 0 {
				return errors.New("--agent is required")
			}
			if err := expandSecretFlags(stateDir, &telegramTok, &feishuID, &feishuSec, &httpToken, &slackBot, &slackApp); err != nil {
				return err
			}
			channelList, err := buildChannels(telegramTok, feishuID, feishuSec, slackBot, slackApp)
			if err != nil {
				return err
			}
			if len(channelList) == 0 && httpAddr == "" {
				return errors.New("at least one channel or --http-addr is required")
			}
			ownerID, err := parseOwner(owner)
			if err != nil {
				return err
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			return serve.Run(ctx, serve.Config{
				Options: compose.Options{
					AgentDir:  agentDirs[0],
					Harness:   harnessName,
					Binary:    binary,
					StateDir:  stateDir,
					Workspace: workspace,
					Version:   version,
				},
				Agents:          agentDirs[1:],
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
	cmd.Flags().StringArrayVar(&agentDirs, "agent", nil, "agent directory; repeat to host another named instance")
	cmd.Flags().StringVar(&harnessName, "harness", "", "override the definition's harness")
	cmd.Flags().StringVar(&binary, "binary", "", "harness binary path")
	cmd.Flags().StringVar(&stateDir, "state", "", "state directory (default $LIPSTICK_STATE or ~/.lipstick)")
	cmd.Flags().StringVar(&workspace, "workspace", "", "override the workspace directory")
	cmd.Flags().StringVar(&telegramTok, "telegram-token", "", "Telegram bot token, or ${secret:name}")
	cmd.Flags().StringVar(&feishuID, "feishu-app-id", "", "Feishu app id, or ${secret:name}")
	cmd.Flags().StringVar(&feishuSec, "feishu-app-secret", "", "Feishu app secret, or ${secret:name}")
	cmd.Flags().StringVar(&owner, "owner", "", "owner handle to pre-bind, e.g. telegram:12345 or feishu:ou_xxx")
	cmd.Flags().DurationVar(&approvalTTL, "approval-timeout", 10*time.Minute, "how long an approval may sit unanswered")
	cmd.Flags().DurationVar(&dreamEvery, "dream-every", 0, "consolidate memory on this interval (0 disables)")
	cmd.Flags().StringVar(&httpAddr, "http-addr", "", "serve the HTTP/SSE face on this address (e.g. 127.0.0.1:7777)")
	cmd.Flags().StringVar(&httpToken, "http-token", "", "bearer token for the HTTP face; required beyond loopback, or ${secret:name}")
	cmd.Flags().StringVar(&slackBot, "slack-bot-token", "", "Slack bot token, or ${secret:name}")
	cmd.Flags().StringVar(&slackApp, "slack-app-token", "", "Slack app-level token for socket mode, or ${secret:name}")
	return cmd
}

func buildChannels(telegramToken, feishuAppID, feishuAppSecret, slackBot, slackApp string) ([]channel.Channel, error) {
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
	if slackBot != "" || slackApp != "" {
		if slackBot == "" || slackApp == "" {
			return nil, errors.New("slack needs both --slack-bot-token and --slack-app-token")
		}
		ch, err := slack.New(slack.Options{BotToken: slackBot, AppToken: slackApp})
		if err != nil {
			return nil, fmt.Errorf("slack: %w", err)
		}
		out = append(out, ch)
	}
	return out, nil
}

// expandSecretFlags resolves ${secret:name} in daemon credentials. Plain
// values are left alone, so a deployment that still passes the token on the
// command line keeps working. The value never stays in the flag after this.
func expandSecretFlags(stateDir string, values ...*string) error {
	need := false
	for _, v := range values {
		if v != nil && strings.Contains(*v, "${secret:") {
			need = true
			break
		}
	}
	if !need {
		return nil
	}
	store, err := credential.Open(stateDir)
	if err != nil {
		return err
	}
	for _, v := range values {
		if v == nil || !strings.Contains(*v, "${secret:") {
			continue
		}
		resolved, err := credential.Resolve(context.Background(), *v, store)
		if err != nil {
			return err
		}
		*v = resolved
	}
	return nil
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
	case channel.NameTelegram, channel.NameFeishu, channel.NameTerminal, channel.NameSlack:
	default:
		return channel.Identity{}, fmt.Errorf("--owner channel %q is not a known channel", parts[0])
	}
	return channel.Identity{Channel: parts[0], User: parts[1]}, nil
}
