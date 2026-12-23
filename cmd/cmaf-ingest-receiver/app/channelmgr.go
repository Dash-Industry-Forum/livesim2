package app

import (
	"context"
	"log/slog"
	"sync"
)

// ChannelMgr is a manager for channel objects.
// The key is the channel name that must be unique.
type ChannelMgr struct {
	mu                           sync.RWMutex
	cfg                          *Config
	defaultTimeShiftBufferDepthS uint32
	defaultReceiveNrRawSegments  uint32
	channels                     map[string]*channel
}

func NewChannelMgr(cfg *Config, defaultTimeShiftBufferDepthS, defaultReceiveNrRawSegments uint32) *ChannelMgr {
	slog.Debug("Creating ChannelMgr", "timeShiftBufferDepthS", defaultTimeShiftBufferDepthS)
	return &ChannelMgr{
		cfg:                          cfg,
		defaultTimeShiftBufferDepthS: defaultTimeShiftBufferDepthS,
		defaultReceiveNrRawSegments:  defaultReceiveNrRawSegments,
		channels:                     make(map[string]*channel),
	}
}

// GetOrAddChannel returns the channel chName and creates it if it does not exist.
// Parallel calls with the same name get the same channel.
func (cm *ChannelMgr) GetOrAddChannel(ctx context.Context, chName, chDir string) *channel {
	if ch, ok := cm.GetChannel(chName); ok {
		return ch
	}
	cm.mu.Lock()
	defer cm.mu.Unlock()
	if ch, ok := cm.channels[chName]; ok {
		return ch // Added by a parallel request
	}

	chCfg := ChannelConfig{
		Name:                 chName,
		ReceiveNrRawSegments: cm.defaultReceiveNrRawSegments,
	}
	if cm.cfg != nil {
		for _, cfg := range cm.cfg.Channels {
			if cfg.Name == chName {
				chCfg = cfg
				break
			}
		}
	}
	if cm.cfg.DefaultUser != "" && chCfg.AuthUser == "" {
		chCfg.AuthUser = cm.cfg.DefaultUser
	}
	if cm.cfg.DefaultPswd != "" && chCfg.AuthPswd == "" {
		chCfg.AuthPswd = cm.cfg.DefaultPswd
	}
	if chCfg.TimeShiftBufferDepthS == 0 {
		chCfg.TimeShiftBufferDepthS = cm.defaultTimeShiftBufferDepthS
	}
	ch := newChannel(ctx, chCfg, chDir)
	cm.channels[chName] = ch
	slog.Debug("Created new channel", "name", chName, "dir", chDir)
	return ch
}

func (cm *ChannelMgr) GetChannel(chName string) (*channel, bool) {
	cm.mu.RLock()
	fs, ok := cm.channels[chName]
	cm.mu.RUnlock()
	return fs, ok
}

// WaitAll waits for all channel goroutines to finish.
// Should be called after context cancellation to ensure clean shutdown.
func (cm *ChannelMgr) WaitAll() {
	cm.mu.RLock()
	channels := make([]*channel, 0, len(cm.channels))
	for _, ch := range cm.channels {
		channels = append(channels, ch)
	}
	cm.mu.RUnlock()

	for _, ch := range channels {
		ch.Wait()
	}
}
