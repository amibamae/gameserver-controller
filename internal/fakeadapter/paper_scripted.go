// Paper scripting support for fake adapters. See scripted.go for patterns.
package fakeadapter

import (
	"encoding/json"
)

// PaperScript defines a scriptable reply for paper game capabilities.
type PaperScript struct {
	Capability string
	Input      json.RawMessage
	Output     interface{} // can be map[string]any for dynamic responses
	Err        error
}

// NewPaperScript creates a new paper scripted response.
func NewPaperScript(capability string, output interface{}) *PaperScript {
	return &PaperScript{
		Capability: capability,
		Output:     output,
	}
}

// AddError sets an error for the script reply.
func (p *PaperScript) AddError(err error) {
	if p.Err == nil {
		p.Err = err
	}
}
