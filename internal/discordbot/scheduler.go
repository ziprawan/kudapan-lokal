package discordbot

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"kudapan_lokal/internal/mdbdiff"
	"kudapan_lokal/internal/server"
	"kudapan_lokal/internal/watcher"
)

// DefaultInterval is the default schedule check interval (once per hour).
const DefaultInterval = time.Hour

// MessageSender sends a notification message to a Discord channel.
type MessageSender interface {
	SendChannelMessage(ctx context.Context, channelID, content, roleID string) error
}

// SchedulerConfig configures the Champions Meeting Discord notification scheduler.
type SchedulerConfig struct {
	Server       server.ID
	MasterDBPath string
	Interval     time.Duration
	CheckOnStart bool
}

// SchedulerOption customizes a Scheduler instance.
type SchedulerOption func(*Scheduler)

// WithLogger sets the logger used by Scheduler.
func WithLogger(l *log.Logger) SchedulerOption {
	return func(s *Scheduler) {
		if l != nil {
			s.logger = l
		}
	}
}

// WithClock overrides the clock used by Scheduler.
func WithClock(now func() time.Time) SchedulerOption {
	return func(s *Scheduler) {
		if now != nil {
			s.now = now
		}
	}
}

// WithAlignmentOffset configures the offset past the top of the hour for
// whole-hour schedule alignment (including 0 for exact :00:00 alignment).
func WithAlignmentOffset(offset time.Duration) SchedulerOption {
	return func(s *Scheduler) {
		s.alignmentOffset = offset
	}
}

// Scheduler periodically checks master.mdb for Champions Meeting round starts
// and broadcasts notifications to configured Discord guild channels.
type Scheduler struct {
	cfg             SchedulerConfig
	store           GuildStore
	sender          MessageSender
	logger          *log.Logger
	now             func() time.Time
	alignmentOffset time.Duration
}

// NewScheduler constructs a Champions Meeting Discord notification Scheduler.
func NewScheduler(cfg SchedulerConfig, store GuildStore, sender MessageSender, opts ...SchedulerOption) (*Scheduler, error) {
	if store == nil {
		return nil, errors.New("discord store cannot be nil")
	}
	if sender == nil {
		return nil, errors.New("discord message sender cannot be nil")
	}
	if !cfg.Server.Valid() {
		cfg.Server = server.EN
	}
	if strings.TrimSpace(cfg.MasterDBPath) == "" {
		cfg.MasterDBPath = server.NewPaths("").MasterDB(cfg.Server)
	}
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}

	s := &Scheduler{
		cfg:             cfg,
		store:           store,
		sender:          sender,
		logger:          log.Default(),
		now:             time.Now,
		alignmentOffset: watcher.DefaultAlignmentOffset,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	if s.alignmentOffset < 0 {
		return nil, fmt.Errorf("alignment offset cannot be negative: %s", s.alignmentOffset)
	}
	if s.alignmentOffset >= time.Hour {
		return nil, fmt.Errorf("alignment offset must be less than 1h: %s", s.alignmentOffset)
	}
	return s, nil
}

// Run runs the hourly Champions Meeting check loop aligned via
// watcher.NextAlignedTimeWithOffset until ctx is canceled.
func (s *Scheduler) Run(ctx context.Context) error {
	s.logger.Printf("[%s] discord scheduler started (interval=%s, offset=%s, check_on_start=%v, db=%q)",
		s.cfg.Server, s.cfg.Interval, s.alignmentOffset, s.cfg.CheckOnStart, s.cfg.MasterDBPath)

	runOnce := func() {
		sent, err := s.RunOnce(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.logger.Printf("[%s] [discord-schedule] check failed: %v", s.cfg.Server, err)
			return
		}
		if sent > 0 {
			s.logger.Printf("[%s] [discord-schedule] sent %d Champions Meeting notification(s)", s.cfg.Server, sent)
		}
	}

	if s.cfg.CheckOnStart {
		runOnce()
		if ctx.Err() != nil {
			s.logger.Printf("[%s] discord scheduler stopping: %v", s.cfg.Server, ctx.Err())
			return ctx.Err()
		}
	}

	var lastTarget time.Time
	for {
		now := s.now()
		nextAt := watcher.NextAlignedTimeWithOffset(now, s.cfg.Interval, s.alignmentOffset)
		if !lastTarget.IsZero() && !nextAt.After(lastTarget) {
			nextAt = lastTarget.Add(s.cfg.Interval)
		}
		lastTarget = nextAt

		wait := nextAt.Sub(now)
		if wait < 0 {
			wait = 0
		}
		s.logger.Printf("[%s] [discord-schedule] next check scheduled at %s (in %s)",
			s.cfg.Server, nextAt.Format("2006-01-02 15:04:05 MST"), wait.Round(time.Second))

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			s.logger.Printf("[%s] discord scheduler stopping: %v", s.cfg.Server, ctx.Err())
			return ctx.Err()
		case <-timer.C:
			runOnce()
		}
	}
}

// RunOnce checks master.mdb for unnotified Champions Meeting round starts and
// broadcasts any active milestone notifications to all configured Discord guilds.
func (s *Scheduler) RunOnce(ctx context.Context) (int, error) {
	if _, err := os.Stat(s.cfg.MasterDBPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}

	now := s.now().UTC()
	lastID, ok, err := s.store.LastNotifiedID(ctx, s.cfg.Server, EventTypeChampionsMeeting)
	if err != nil {
		return 0, err
	}
	if !ok {
		seedID, err := mdbdiff.MaxPastChampionsRoundMilestoneID(s.cfg.MasterDBPath, now)
		if err != nil {
			return 0, err
		}
		if _, err := s.store.EnsureLastNotifiedID(ctx, s.cfg.Server, EventTypeChampionsMeeting, seedID); err != nil {
			return 0, err
		}
		s.logger.Printf("[%s] [discord-schedule] initialized %s cursor at id=%d", s.cfg.Server, EventTypeChampionsMeeting, seedID)
		return 0, nil
	}

	milestones, err := mdbdiff.LoadChampionsRoundMilestonesAfter(s.cfg.MasterDBPath, lastID)
	if err != nil {
		return 0, fmt.Errorf("load champions round milestones: %w", err)
	}
	if len(milestones) == 0 {
		return 0, nil
	}

	guilds, err := s.store.ListDiscordEventGuilds(ctx, s.cfg.Server)
	if err != nil {
		return 0, err
	}

	sentCount := 0
	for _, m := range milestones {
		if now.Before(m.StartTime) {
			break
		}
		if !now.Before(m.EndTime) {
			if err := s.store.SetLastNotifiedID(ctx, s.cfg.Server, EventTypeChampionsMeeting, m.ID); err != nil {
				return sentCount, err
			}
			continue
		}

		for _, g := range guilds {
			msg := FormatChampionsRoundMessageForServer(s.cfg.Server, m, g.RoleID)
			if err := s.sender.SendChannelMessage(ctx, g.ChannelID, msg, g.RoleID); err != nil {
				return sentCount, fmt.Errorf("notify guild %q channel %q: %w", g.GuildID, g.ChannelID, err)
			}
			sentCount++
		}

		if err := s.store.SetLastNotifiedID(ctx, s.cfg.Server, EventTypeChampionsMeeting, m.ID); err != nil {
			return sentCount, err
		}
	}
	return sentCount, nil
}

// FormatChampionsRoundMessage formats a Discord notification for a Champions
// Meeting round start milestone, prepending a role mention when roleID is set.
func FormatChampionsRoundMessage(m mdbdiff.ChampionsRoundMilestone, roleID string) string {
	return FormatChampionsRoundMessageForServer("", m, roleID)
}

// FormatChampionsRoundMessageForServer formats a Discord Champions Meeting
// notification prefixed with srv.Tag() when srv is valid.
func FormatChampionsRoundMessageForServer(srv server.ID, m mdbdiff.ChampionsRoundMilestone, roleID string) string {
	var sb strings.Builder
	if roleID := strings.TrimSpace(roleID); roleID != "" {
		fmt.Fprintf(&sb, "<@&%s>\n", roleID)
	}

	title := strings.TrimSpace(m.Title)
	if title == "" {
		title = fmt.Sprintf("Champions Meeting #%d", m.ChampionsID)
	}
	if srv.Valid() {
		fmt.Fprintf(&sb, "**%s [Champions Meeting] #%d %s — %s**", srv.Tag(), m.ChampionsID, title, m.RoundLabel())
	} else {
		fmt.Fprintf(&sb, "**[Champions Meeting] #%d %s — %s**", m.ChampionsID, title, m.RoundLabel())
	}
	if course := strings.TrimSpace(m.Course); course != "" {
		fmt.Fprintf(&sb, "\nCourse: %s", course)
	}
	startUnix := m.StartTime.UTC().Unix()
	endUnix := m.EndTime.UTC().Unix()
	fmt.Fprintf(&sb, "\nStart: <t:%d:f> (<t:%d:R>)", startUnix, startUnix)
	fmt.Fprintf(&sb, "\nEnd: <t:%d:f> (<t:%d:R>)", endUnix, endUnix)
	return sb.String()
}
