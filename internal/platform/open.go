package platform

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

func RevealPath(raw string) (string, error) {
	expanded, err := ExpandPath(raw)
	if err != nil {
		return "", err
	}
	path, err := filepath.Abs(expanded)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		path = filepath.Dir(path)
	}
	switch runtime.GOOS {
	case "darwin":
		err = exec.Command("open", path).Run()
	case "linux":
		err = exec.Command("xdg-open", path).Run()
	case "windows":
		err = launch("explorer", path)
	default:
		err = fmt.Errorf("unsupported platform: %s", runtime.GOOS)
	}
	return path, err
}

func OpenBrowser(rawURL string) error {
	switch runtime.GOOS {
	case "darwin":
		return launch("open", rawURL)
	case "linux":
		return launch("xdg-open", rawURL)
	case "windows":
		return launch("rundll32", "url.dll,FileProtocolHandler", rawURL)
	default:
		return fmt.Errorf("unsupported platform: %s", runtime.GOOS)
	}
}

func launch(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}
