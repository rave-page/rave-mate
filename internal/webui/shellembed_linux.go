//go:build linux && shellembed

package webui

import _ "embed"

// Embedded Linux window child (native/zigui linshell, staged by scripts/build-zig.sh). Same reason as
// shellembed_windows.go: the Linux self-updater replaces ONE binary, so only an embedded child
// reaches updated installs, and the hash-stamped extraction rules out version skew. It dlopens
// GTK 4 / WebKitGTK 6.0 at runtime, so carrying it costs nothing on a box without them.
//
//go:embed embedded/rave-shell
var embeddedShell []byte
