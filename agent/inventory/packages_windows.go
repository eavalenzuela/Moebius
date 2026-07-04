//go:build windows

package inventory

import (
	"golang.org/x/sys/windows/registry"

	"github.com/eavalenzuela/Moebius/shared/protocol"
)

// uninstallPath is the registry location that records installed software
// (the same data Add/Remove Programs displays).
const uninstallPath = `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`

// uninstallHives lists the hive/view combinations to enumerate: 64-bit and
// 32-bit machine-wide installs plus per-user installs.
var uninstallHives = []struct {
	root   registry.Key
	access uint32
}{
	{registry.LOCAL_MACHINE, registry.READ | registry.WOW64_64KEY},
	{registry.LOCAL_MACHINE, registry.READ | registry.WOW64_32KEY},
	{registry.CURRENT_USER, registry.READ},
}

func collectPackages() ([]protocol.PackageRef, error) {
	seen := make(map[string]bool)
	var pkgs []protocol.PackageRef

	for _, hive := range uninstallHives {
		refs, err := readUninstallKey(hive.root, hive.access)
		if err != nil {
			continue // hive/view may not exist (e.g. WOW6432Node on 32-bit)
		}
		for _, ref := range refs {
			key := ref.Name + "\x00" + ref.Version
			if seen[key] {
				continue
			}
			seen[key] = true
			pkgs = append(pkgs, ref)
		}
	}

	return pkgs, nil
}

// readUninstallKey enumerates one registry uninstall hive and returns the
// installed software entries it describes.
func readUninstallKey(root registry.Key, access uint32) ([]protocol.PackageRef, error) {
	k, err := registry.OpenKey(root, uninstallPath, access)
	if err != nil {
		return nil, err
	}
	defer func() { _ = k.Close() }()

	subkeys, err := k.ReadSubKeyNames(-1)
	if err != nil {
		return nil, err
	}

	var pkgs []protocol.PackageRef
	for _, name := range subkeys {
		sub, err := registry.OpenKey(root, uninstallPath+`\`+name, access)
		if err != nil {
			continue
		}

		displayName, _, err := sub.GetStringValue("DisplayName")
		if err != nil || displayName == "" {
			_ = sub.Close()
			continue
		}
		// Skip system components hidden from Add/Remove Programs.
		if v, _, err := sub.GetIntegerValue("SystemComponent"); err == nil && v == 1 {
			_ = sub.Close()
			continue
		}
		version, _, _ := sub.GetStringValue("DisplayVersion")
		_ = sub.Close()

		pkgs = append(pkgs, protocol.PackageRef{
			Name:    displayName,
			Version: version,
			Manager: "msi",
		})
	}
	return pkgs, nil
}
