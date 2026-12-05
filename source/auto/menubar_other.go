//go:build !darwin

package auto

func newPlatformMenubarDriver() MenubarDriver {
	return nil
}
