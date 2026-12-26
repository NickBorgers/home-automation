package statetracking

import (
	"fmt"
	"path/filepath"

	pkgha "homeautomation/pkg/ha"
	"homeautomation/pkg/plugin"
	"homeautomation/pkg/shadowstate"
	pkgstate "homeautomation/pkg/state"
)

func init() {
	plugin.Register(plugin.PluginInfo{
		Name:        "statetracking",
		Description: "State tracking - computes derived states and sleep detection",
		Priority:    plugin.PriorityDefault,
		Order:       10, // First - other plugins depend on derived states
		Factory:     createPlugin,
	})
}

// createPlugin creates a new StateTracking plugin instance from the plugin context.
func createPlugin(ctx *plugin.Context) (plugin.Plugin, error) {
	// Unwrap the interfaces to get the internal types
	haClient := pkgha.UnwrapClient(ctx.HAClient)
	if haClient == nil {
		return nil, fmt.Errorf("statetracking plugin requires internal ha.HAClient")
	}

	stateManager := pkgstate.UnwrapManager(ctx.StateManager)
	if stateManager == nil {
		return nil, fmt.Errorf("statetracking plugin requires internal state.Manager")
	}

	cfg, err := LoadConfig(filepath.Join(ctx.ConfigDir, ConfigFileName))
	if err != nil {
		return nil, err
	}

	manager := NewManager(ctx.ShutdownCtx, haClient, stateManager, ctx.Logger, ctx.ReadOnly, ctx.Registry, ctx.SoCoCliURL, ctx.AlertNotifier)
	manager.SetMasterBedroomDoorSensor(cfg.MasterBedroomDoorSensor)
	if g := cfg.GuestAsleepWhenEmpty; g != nil {
		manager.SetGuestAsleepWhenEmpty(ctx.Occupancy, g.Areas, g.EmptyFor)
	}
	return &pluginAdapter{manager: manager}, nil
}

// pluginAdapter wraps the Manager to implement the plugin.Plugin interface.
type pluginAdapter struct {
	manager *Manager
}

func (p *pluginAdapter) Name() string {
	return "statetracking"
}

func (p *pluginAdapter) Start() error {
	return p.manager.Start()
}

func (p *pluginAdapter) Stop() {
	p.manager.Stop()
}

// Implement plugin.Resettable
func (p *pluginAdapter) Reset() error {
	return p.manager.Reset()
}

// Implement plugin.ShadowStateProvider
func (p *pluginAdapter) GetShadowState() shadowstate.PluginShadowState {
	return p.manager.GetShadowState()
}

// GetManager returns the underlying Manager instance.
func (p *pluginAdapter) GetManager() *Manager {
	return p.manager
}
