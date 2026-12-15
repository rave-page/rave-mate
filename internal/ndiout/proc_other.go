//go:build !windows

package ndiout

// Spawn is unsupported off Windows (the frame source is Spout/D3D11).
func Spawn() (Proc, error) { return nil, ErrUnsupported }
