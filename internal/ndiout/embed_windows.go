//go:build windows && encembed

package ndiout

import _ "embed"

// Embedded NDI child (native/zigndi, staged by scripts/build-zig.*). Same reason as the encoder and
// keeper children: the self-updater swaps only rave-mate.exe, so a sidecar-only child never reaches
// updated installs.
//
//go:embed embedded/rave-mate-ndi.exe
var embeddedNDI []byte
