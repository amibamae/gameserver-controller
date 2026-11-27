package controllerruntime

import (
	"github.com/amibamae/gameserver-controller/internal/config"
)

// adapterPapergame is the implementation's settings for the Paper game server.
type adapterPapergame struct {
	config config.AdapterProfile `mapstructure:"game.paper"`
}

func init() {
	registerAdapter(config.Implementation{
		Name:    "adapter.papergame",
		Category: "game",
	}, adapterBuilder{
		check: func(adapterBuild) error {
			return nil
		},
		build: func(ab adapterBuild) (builtAdapter, error) {
			return builtAdapter{}, nil
		},
	})
}
