package main

import "github.com/spf13/cobra"

var testVerbose bool

var testCmd = &cobra.Command{
	Use:                "test [module@version]",
	Short:              "Verify a module's installed artifacts",
	Long:               `Test builds and installs the selected module matrix, then verifies that the resulting artifacts are usable from a consumer's perspective.`,
	Args:               cobra.ExactArgs(1),
	FParseErrWhitelist: cobra.FParseErrWhitelist{UnknownFlags: true},
	RunE:               runTest,
}

func init() {
	testCmd.Flags().BoolVarP(&testVerbose, "verbose", "v", false, "Enable verbose build/test output")
	rootCmd.AddCommand(testCmd)
}

func runTest(cmd *cobra.Command, args []string) error {
	// Reuse the verbose-redirection logic in buildModule by toggling the
	// shared makeVerbose flag for the duration of the test run.
	savedVerbose := makeVerbose
	makeVerbose = testVerbose
	defer func() { makeVerbose = savedVerbose }()

	return runBuild(cmd, args[0], true)
}
