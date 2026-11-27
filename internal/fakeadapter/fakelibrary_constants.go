package fakeadapter

import (
	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// Global map of registered adapter implementations by ID.
var registeredImpls = make(map[string]adapter.Implementation)

// Common constants used across fake adapter implementations
var (
	paperImplVersion      = "draft-1"
	paperContractVersion  = "game.paper.v1-draft"
	scriptProtocolVersion = "0.21.0-draft"
	scriptImplVersion     = "draft-1"
	scriptContractVersion = "script.v1-draft"
)
