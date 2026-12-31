package apps

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/yundera/maison/internal/dockerx"
)

// InstalledCheck answers "is this app installed?" for the Backups page and its bulk
// deletes (docs/backup.md, "Deleting in bulk"). Build one per question asked: it reads
// Docker at most once, and only if a folder needs it.
//
// A folder at AppData/<app> is not enough. Removing an app outside Maison, or an old
// migration, leaves its folder behind with no compose file and no container, and
// calling that installed put apps nobody has any more in the installed list, with no
// tile and no way to clear their backups.
func (r *Registry) InstalledCheck(ctx context.Context) func(app string) bool {
	return NewInstalledCheck(r.cfg.AppsDir(), path.Join(filepath.ToSlash(r.cfg.DataHostPath), "AppData"),
		func() ([]dockerx.Container, error) {
			if r.dx == nil {
				return nil, errNoDocker
			}
			return r.dx.ListAllContainers(ctx)
		})
}

// NewInstalledCheck is InstalledCheck with its container listing injected. appsDir is
// the apps folder as this process sees it, hostAppsDir as Docker does.
//
//   - no folder: not installed.
//   - a folder with a docker-compose.yml: installed.
//   - a folder without one: installed only if a container belongs to the project of
//     that name, or uses the folder. A stopped container counts.
//
// The answer permits deleting backups, so every doubt — a folder that cannot be read,
// a daemon that does not answer — is "installed".
func NewInstalledCheck(appsDir, hostAppsDir string, list func() ([]dockerx.Container, error)) func(app string) bool {
	containers := sync.OnceValues(list)
	return func(app string) bool {
		dir := filepath.Join(appsDir, app)
		if _, err := os.Stat(dir); err != nil {
			return !errors.Is(err, fs.ErrNotExist)
		}
		if _, err := os.Stat(filepath.Join(dir, "docker-compose.yml")); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
		all, err := containers()
		if err != nil {
			return true
		}
		host := path.Join(hostAppsDir, app)
		for _, c := range all {
			if c.Project == app || within(host, c.WorkingDir) {
				return true
			}
			for _, src := range c.Mounts {
				if within(host, src) {
					return true
				}
			}
		}
		return false
	}
}

// within reports whether p is dir or below it. Both are paths on the Docker host.
func within(dir, p string) bool {
	return p == dir || strings.HasPrefix(p, dir+"/")
}
