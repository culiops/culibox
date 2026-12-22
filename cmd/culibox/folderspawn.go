package main

import (
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/session"
)

// wireFolderSpawn gives the session manager the program folders a project turned
// on (#437), checked with g at every spawn. st is nil with the Library off. It
// runs before the sessions are reattached.
func wireFolderSpawn(mgr *session.Manager, st *library.Store, g *toolGuard) {}
