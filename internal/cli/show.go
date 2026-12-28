package cli

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/udit-001/pharos/internal/urls"
)

// dashboardOrigin returns the origin for printed dashboard URLs: the port of
// a running server (server.pid) when one is up, else the configured port.
func dashboardOrigin() string {
	if port, ok := runningServerPort(); ok {
		return urls.Origin(port)
	}
	return urls.Origin(configPort())
}

type showSpec struct {
	urlPath func(wsName string) string
	label   string
}

func runShow(cmd *cobra.Command, spec showSpec) error {
	s := mustStore(cmd)
	wsName, _ := cmd.Flags().GetString("workspace")

	wsStore, err := resolveWorkspace(s, wsName)
	if err != nil {
		return err
	}
	ws := wsStore.Workspace()

	url := dashboardOrigin() + spec.urlPath(ws.Name)

	if jsonEnabled(cmd) {
		printJSON(map[string]string{"url": url})
		return nil
	}

	fmt.Println()
	fmt.Printf("  View %s at: %s\n", spec.label, url)
	fmt.Printf("  Dashboard must be running (use 'pharos start').\n")
	fmt.Println()
	return nil
}
