// Installed manifests, for updates and verify: one per depot in
// PLATYPUS_PLUGIN_DATA/manifests/<app>/<depot>_<gid>.manifest.
package depot

import (
	"os"
	"path/filepath"
	"strconv"
)

// SaveManifest stores an installed manifest's raw bytes.
func SaveManifest(dataDir string, appID, depotID uint32, gid uint64, raw []byte) error {
	dir := filepath.Join(dataDir, "manifests", itoa(appID))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, manifestName(depotID, gid)+".new")
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, manifestName(depotID, gid)))
}

func manifestName(depotID uint32, gid uint64) string {
	return itoa(depotID) + "_" + itoa64(gid) + ".manifest"
}

func itoa(n uint32) string { return strconv.FormatUint(uint64(n), 10) }

func itoa64(n uint64) string { return strconv.FormatUint(n, 10) }
