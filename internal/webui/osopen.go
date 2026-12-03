package webui

import (
	"os/exec"
	"runtime"
)

// openURL opens a URL (or file path) in the OS default handler. User-initiated only; the openers
// are GUI-subsystem (rundll32) or non-Windows, so no console window can appear.
func openURL(url string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start() // spawn:visible - GUI opener
	case "darwin":
		return exec.Command("open", url).Start() // spawn:visible - GUI opener
	default:
		return exec.Command("xdg-open", url).Start() // spawn:visible - GUI opener
	}
}
