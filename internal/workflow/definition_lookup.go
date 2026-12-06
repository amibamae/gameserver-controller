package workflow

// Lookup returns the definition shared by operation planning and execution.
func (d *Definitions) Lookup(operationType string) (Definition, bool) {
	return d.get(operationType)
}
