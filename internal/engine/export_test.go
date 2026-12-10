package engine

// HoldPrune makes lazy prunes believe another prune is running until the
// returned function is called.
func (e *Engine) HoldPrune() (release func()) {
	e.pruneMu.Lock()
	return e.pruneMu.Unlock
}
