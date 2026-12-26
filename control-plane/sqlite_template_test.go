package main

import (
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/storetest"
)

func openMigratedSQLite(path string) (*store.SQL, error) { return storetest.OpenMigratedSQLite(path) }
