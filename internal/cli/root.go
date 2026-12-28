// Package cli carries the root command the service hangs its subcommands
// off: the banner, the log level and the config file every command reads.
package cli

import (
	"fmt"
	"path"

	"github.com/averios-gmbh/magma/internal/log"
	"github.com/mbndr/figlet4go"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

// EnvPrefix is the environment prefix the config keys read under.
var EnvPrefix = "APP"

var cfgFile string

// RootCmd is the root command. The banner prints and the log level is set
// before every subcommand runs; the config file is read during init.
var RootCmd = &cobra.Command{
	PersistentPreRun: func(cmd *cobra.Command, args []string) {
		appName := viper.GetString("APP_NAME")
		if appName == "" {
			appName = "magma"
		}
		commitHash := viper.GetString("COMMIT_HASH")
		if commitHash == "" {
			commitHash = "dev"
		}
		printBanner(appName, commitHash)
		log.SetLogging(viper.GetString("LOG_LEVEL"))
	},
}

func init() {
	cobra.OnInitialize(initConfig)
	// Allow --config flag to specify config file path
	RootCmd.PersistentFlags().StringVar(&cfgFile, "config", "./config.yaml", "config file (default is ./config.yaml)")
}

func initConfig() {
	if cfgFile != "" {
		// Use config file from flag
		viper.SetConfigFile(cfgFile)
	} else {
		// Default config path
		viper.AddConfigPath(".")
		viper.SetConfigName(path.Base(cfgFile))
		viper.SetConfigType(path.Ext(cfgFile)[1:])
	}

	// Read environment variables as well
	viper.SetEnvPrefix("")
	viper.AutomaticEnv()

	// Read config file
	fmt.Printf("use config file: %s\n", viper.ConfigFileUsed())
	if err := viper.ReadInConfig(); err != nil {
		fmt.Println("Error reading config file:", err)
	}
}

// printBanner renders the app name as figlet art and reports the version.
func printBanner(name, version string) {
	ascii := figlet4go.NewAsciiRender()
	renderStr, _ := ascii.Render(name)
	fmt.Print(renderStr)
	if version != "" {
		fmt.Printf("Software Version %s\n", version)
	}
}
