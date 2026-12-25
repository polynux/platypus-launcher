package cloudsync

import (
	"os/user"

	"platypus/internal/paths"
	"platypus/internal/types"
)

// ContextFor builds the CloudContext for a launch. windows says the game runs
// through Wine or Proton, with prefixDir the folder that holds drive_c and
// winUser the Windows user name inside it ("" takes the current user's name).
func ContextFor(home string, windows bool, installDir, prefixDir, winUser string) types.CloudContext {
	cc := types.CloudContext{
		OS:         "linux",
		Home:       home,
		XDGData:    paths.BaseDataDirFor(home),
		XDGConfig:  paths.BaseConfigDirFor(home),
		InstallDir: installDir,
	}
	if windows {
		cc.OS = "windows"
		cc.PrefixDir = prefixDir
		cc.WinUser = winUser
		if cc.WinUser == "" {
			if u, err := user.Current(); err == nil {
				cc.WinUser = u.Username
			}
		}
	}
	return cc
}
