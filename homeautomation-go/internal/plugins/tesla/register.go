package tesla

import (
	"context"

	teslaapi "homeautomation/internal/tesla"
	pkgha "homeautomation/pkg/ha"
	"homeautomation/pkg/plugin"
	"homeautomation/pkg/shadowstate"
	pkgstate "homeautomation/pkg/state"
)

func init() {
	plugin.Register(plugin.PluginInfo{
		Name:        "tesla",
		Description: "Tesla Fleet API: polls vehicle and Powerwall state, and signs vehicle commands",
		Priority:    plugin.PriorityDefault,
		Order:       96, // isGridAvailable, its one output that a plugin reads, arrives as a state change
		Factory:     createPlugin,
	})
}

// createPlugin builds the Tesla plugin. It talks straight to Tesla and keeps
// what it learns in shadow state. It reads the state manager only for
// currentEnergyLevel, which drives energy-level charging. It writes to Home
// Assistant only to publish Powerwall power flows as sensor entities, and to set
// isGridAvailable from the Powerwalls' grid state.
func createPlugin(ctx *plugin.Context) (plugin.Plugin, error) {
	stateManager := pkgstate.UnwrapManager(ctx.StateManager)
	manager := NewManager(ctx.ShutdownCtx, ctx.Logger, ctx.ReadOnly, stateManager, ctx.Registry,
		ctx.Latitude, ctx.Longitude)
	if publisher, ok := ctx.HAClient.(pkgha.StatePublisher); ok {
		manager.SetStatePublisher(publisher)
	}
	return &pluginAdapter{manager: manager}, nil
}

type pluginAdapter struct {
	manager *Manager
}

func (p *pluginAdapter) Name() string { return "tesla" }
func (p *pluginAdapter) Start() error { return p.manager.Start() }
func (p *pluginAdapter) Stop()        { p.manager.Stop() }
func (p *pluginAdapter) Reset() error { return p.manager.Reset() }

// EnergySites and Enabled let the HTTP API wire up the Powerwall site lookup
// without either package importing the other: cmd/app matches this shape
// structurally. Only the lookup is exposed. Changing a reserve stays on the
// Manager, alongside the vehicle Commander, where an automation can reach it
// and an HTTP caller cannot.
func (p *pluginAdapter) EnergySites(ctx context.Context) ([]teslaapi.EnergySite, error) {
	return p.manager.EnergySites(ctx)
}

// Enabled reports whether Tesla credentials were found.
func (p *pluginAdapter) Enabled() bool { return p.manager.Enabled() }

func (p *pluginAdapter) GetShadowState() shadowstate.PluginShadowState {
	return p.manager.GetShadowState()
}

func (p *pluginAdapter) GetManager() *Manager { return p.manager }

// TeslaAuthenticator exposes the OAuth handler to cmd/app, which hands it to
// the API server so the login and callback endpoints work. It returns nil when
// Tesla credentials are absent.
func (p *pluginAdapter) TeslaAuthenticator() *teslaapi.Authenticator {
	return p.manager.Authenticator()
}
