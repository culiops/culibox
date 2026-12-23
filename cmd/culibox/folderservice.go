package main

import "github.com/culiops/culibox/internal/library"

// wireFolderService gives the Library service what it needs to check and add a
// program folder (#437): the view of this machine and the live list (g), and
// probe, which asks the box image for programs; nil without a box layer. Call it
// after g.use: a folder checked with an empty view is refused.
func wireFolderService(svc *library.Service, st *library.Store, g *toolGuard, probe func([]string) (map[string]bool, error)) {
	svc.SetFolderEnv(g.Env(), probe, g)
}
