package main

import (
	"os"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/platform"
	"github.com/enr/paq/internal/registry"
	"github.com/enr/paq/internal/ui"
	"github.com/spf13/cobra"
)

var configShowCmd = &cobra.Command{
	Use:   "show",
	Short: "Show the evaluated configuration path and its data",
	Long:  "Show the path of the user configuration file and what chose it, the effective default install directories, the registry cache location, and the apps it declares.",
	Args:  cobra.NoArgs,
	RunE:  runConfigShow,
}

// manifestSource names the flag or variable that chose the manifest's path, or
// "default". It mirrors applyConfigPathOverride.
func manifestSource() string {
	switch {
	case flagLocal:
		return "--local"
	case localMode():
		return "PAQ_LOCAL"
	case flagConfig != "":
		return "--config"
	case os.Getenv("PAQ_CONFIG") != "":
		return "PAQ_CONFIG"
	}
	return "default"
}

func runConfigShow(cmd *cobra.Command, args []string) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}

	path, err := config.UserManifestPath()
	if err != nil {
		return err
	}
	exists := false
	if _, statErr := os.Stat(path); statErr == nil {
		exists = true
	}

	effBin, effOpt := config.DefaultDestRoots(cfg.Defaults)

	registryDir, err := registry.Dir()
	if err != nil {
		return err
	}
	_, registryMeta, registryOpenErr := registry.Open()

	return ui.PrintConfigShow(path, manifestSource(), exists, cfg.Defaults, effBin, effOpt, platform.Detect().Ext, cfg.Apps, cfg.Registry, registryDir, registryMeta, registryOpenErr)
}
