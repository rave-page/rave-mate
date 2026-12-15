//go:build !windows || !encembed

package ndiout

// No embedded child in this build; exePath falls back to the sidecar / dev tree.
var embeddedNDI []byte
