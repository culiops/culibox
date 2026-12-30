package main

import (
	"errors"
	"fmt"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/datacompat"
	"github.com/culiops/culibox/internal/launcher"
)

// commandSource says which project's tokens `culibox env` gets: the launcher's
// answer, or a refusal while the profiles.json at profilesPath could not be read,
// for any reason (parseErr). The launcher then holds config.json's projects as
// they were before the user changed them, so a command would get tokens the user
// has since taken from it, by setting the project to Box or by saving a Box
// project below it.
func commandSource(lnch *launcher.AgentLauncher, profilesPath string, parseErr error) broker.CommandSource {
	if parseErr == nil {
		return lnch.CommandProject
	}
	refusal := fmt.Errorf("%s cannot be read, so CuliBox cannot tell what your projects allow; fix the file and restart CuliBox", profilesPath)
	// A parse error can quote what the file holds, an env value too, so it stays in
	// CuliBox's log. The one for a newer file has only the path and two versions,
	// and it is the one that says there is nothing to fix in the file.
	if errors.Is(parseErr, datacompat.ErrNewer) {
		refusal = fmt.Errorf("%w (%w)", refusal, parseErr)
	}
	return func(string, string) (string, []config.StaticToken, error) { return "", nil, refusal }
}
