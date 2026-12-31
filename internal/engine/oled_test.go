package engine

// OLEDSnapshot returns the picture on the OLED.
func (e *Engine) OLEDSnapshot() [1024]byte {
	e.mu.RLock()
	oled := e.oled
	e.mu.RUnlock()
	if oled == nil {
		return [1024]byte{}
	}
	return oled.Snapshot()
}
