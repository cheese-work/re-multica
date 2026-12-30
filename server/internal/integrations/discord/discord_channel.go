package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/multica-ai/multica/server/internal/integrations/channel"
)

// discordChannel is ONE installation's Gateway connection. Discord permits a
// single Gateway session per bot token, so the Supervisor's per-installation
// lease is also what keeps two replicas from fighting over the session.
type discordChannel struct {
	botID   string
	api     *apiClient
	gateway *gatewayConn
	handler channel.InboundHandler
	logger  *slog.Logger
}

func (c *discordChannel) Type() channel.Type { return TypeDiscord }

func (c *discordChannel) Capabilities() channel.Capability {
	return channel.CapText | channel.CapQuoteReply
}

// Disconnect is a no-op: the Gateway session's whole lifetime is scoped to
// Connect (it returns when the run context is cancelled).
func (c *discordChannel) Disconnect(ctx context.Context) error { return nil }

// Send cannot verify a task's audience. Agent replies must go through Outbound.
func (c *discordChannel) Send(context.Context, channel.OutboundMessage) (channel.SendResult, error) {
	return channel.SendResult{}, errors.New("discord: checked task delivery required")
}

// Connect runs the Gateway receive loop until ctx is cancelled (returns nil)
// or the link fails in a way the loop cannot absorb (returns the error, and
// the Supervisor reconnects under backoff).
func (c *discordChannel) Connect(ctx context.Context) error {
	if c.handler == nil {
		return errors.New("discord: inbound handler not configured")
	}
	g := *c.gateway
	g.onMessage = c.handleMessage
	return g.run(ctx)
}

func (c *discordChannel) handleMessage(ctx context.Context, m gatewayMessage) error {
	if m.GuildID == "" && m.Author.ID != "" && !m.Author.Bot && m.Author.ID != c.botID {
		// MESSAGE_CREATE omits the channel type. A failed lookup leaves
		// the message in group mode, which still requires a mention.
		lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if info, err := c.api.getChannel(lookupCtx, m.ChannelID); err == nil {
			m.channelType = info.Type
		}
	}
	msg, ok := inboundFromGatewayMessage(c.botID, m)
	if !ok || (msg.Source.ChatType == channel.ChatTypeGroup && !msg.AddressedToBot) {
		return nil
	}
	return c.handler(ctx, msg)
}

// ChannelDeps are the shared dependencies the Discord Factory closes over.
type ChannelDeps struct {
	Decrypt Decrypter
	Logger  *slog.Logger
	// APIBase overrides the REST root (tests). Empty uses production.
	APIBase string
	// GatewayURL overrides the Gateway endpoint (tests). Empty uses production.
	GatewayURL string
	// Dial overrides the Gateway dialer (tests). Nil uses gorilla.
	Dial wsDialer
}

// RegisterDiscord registers the per-installation Discord Factory so the
// engine.Supervisor builds + supervises one Gateway connection per active
// Discord installation. Same contract as RegisterSlack / RegisterTelegram.
func RegisterDiscord(reg *channel.Registry, deps ChannelDeps) {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	reg.Register(TypeDiscord, func(cfg channel.Config) (channel.Channel, error) {
		var ic installConfig
		if err := json.Unmarshal(cfg.Raw, &ic); err != nil {
			return nil, fmt.Errorf("discord: decode installation config: %w", err)
		}
		token, err := decryptToken(ic.BotTokenEncrypted, deps.Decrypt)
		if err != nil {
			return nil, fmt.Errorf("discord: decrypt bot token: %w", err)
		}
		if token == "" {
			return nil, errors.New("discord: installation has no bot token")
		}
		return &discordChannel{
			botID: ic.AppID,
			api:   newAPIClient(deps.APIBase, token, nil),
			gateway: &gatewayConn{
				botID:  ic.AppID,
				token:  token,
				url:    deps.GatewayURL,
				dial:   deps.Dial,
				logger: logger,
			},
			handler: cfg.Handler,
			logger:  logger,
		}, nil
	})
}
