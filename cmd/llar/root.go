package main

import "github.com/spf13/cobra"

var rootCmd = &cobra.Command{
	Use:   "llar",
	Short: "llar is a cloud-based package manager",
	Long:  `llar is a cloud-based package manager that helps you manage dependencies and build projects.`,
}
