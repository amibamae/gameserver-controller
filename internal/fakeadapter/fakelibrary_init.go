package fakeadapter

import (
	"github.com/amibamae/gameserver-controller/internal/adapter"
)

// Init initializes all fake adapter implementations. Must be called once at program startup.
func Init() {
	registeredImpls["paper"] = &papergameImplementation{id: "paper"}
	registeredImpls["scripted"] = &scriptImplementation{id: "scripted"}
}

// Lookup retrieves an adapter implementation by ID, or nil if not registered.
func Lookup(id string) adapter.Implementation {
	return registeredImpls[id]
}
