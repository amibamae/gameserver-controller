// Package controllerruntime wires game adapters into the runtime registration.
package controllerruntime

import (
	"github.com/amibamae/gameserver-controller/internal/config"
	"github.com/amibamae/gameserver-controller/internal/paper"
)

// PaperSettings is the `paper:` block in controller configuration.
type PaperSettings struct {
	EnvironmentID string `yaml:"environment_id"`
}

func (p *PaperSettings) BoundEnvironment() string { return p.EnvironmentID }

func (p *PaperSettings) Validate(check config.SettingsCheck) {
	check.Require(check.KnownEnvironment(p.EnvironmentID), "environment_id must name a configured environment")
}

func paperConfig(profile config.AdapterProfile) paper.Config {
	p, ok := config.SettingsOf[*PaperSettings](profile)
	if !ok {
		p = &PaperSettings{}
	}
	return paper.Config{
		AdapterID:     profile.ID,
		EnvironmentID: p.EnvironmentID,
	}
}

func init() {
	registerAdapter(config.Implementation{
		Name: "paper", Category: "game", Secrets: []string{},
		NewSettings: func() config.ImplementationSettings { return &PaperSettings{} },
	}, adapterBuilder{
		check: func(b adapterBuild) error {
			_ = paper.New(paperConfig(b.profile)) // Check compiles with validation credentials
			return nil
		},
		build: func(b adapterBuild) (builtAdapter, error) {
			adapter := paper.New(paperConfig(b.profile))
			return builtAdapter{implementation: adapter}, nil
		},
	})
}
