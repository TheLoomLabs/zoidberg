// Command zoidberg starts tools built with zoidberg:
//
//	zoidberg init ops                # create the ops project in ./ops
//	cd ops && go mod tidy
//	zoidberg new app backup run      # add the action `ops app backup run`
//	zoidberg release-setup           # in a project made before init wrote it
//
// Each action gets its own file with a stub that fails until its steps are
// written. registry.go, which lists them, is generated; main.go is yours.
// init also writes GitHub Actions workflows that test every push and release
// a pushed tag with GoReleaser; release-setup adds the release part to an
// existing project.
package main

import (
	"fmt"
	"os"
	"runtime/debug"

	"github.com/spf13/cobra"
)

func main() {
	if err := command().Execute(); err != nil {
		os.Exit(1)
	}
}

func command() *cobra.Command {
	root := &cobra.Command{
		Use:          "zoidberg",
		Short:        "Start and extend tools built with zoidberg",
		SilenceUsage: true,
		Version:      displayVersion(),
	}

	var module, replace string
	initCmd := &cobra.Command{
		Use:   "init <tool>",
		Short: "Create a new tool project in ./<tool>",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			tool := args[0]
			if module == "" {
				module = tool
			}
			if err := initProject(tool, project{Tool: tool, Module: module, Version: version(), Replace: replace}); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "created %s\nnext: cd %s && go mod tidy\nthen add an action: zoidberg new <system> <resource> <action>\n", tool, tool)
			return nil
		},
	}
	initCmd.Flags().StringVar(&module, "module", "", "Go module path (default <tool>)")
	initCmd.Flags().StringVar(&replace, "replace", "", "build against the zoidberg checkout in this directory, not a published version")

	newCmd := &cobra.Command{
		Use:   "new <system> <resource> <action>",
		Short: "Add a stub action to the tool in the current directory",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			file, existing, err := newAction(".", action{System: args[0], Resource: args[1], Name: args[2]})
			if err != nil {
				return err
			}
			if existing {
				fmt.Fprintf(cmd.OutOrStdout(), "registered existing %s in %s\n", file, registry)
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "created %s and updated %s\n", file, registry)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "next: write its steps, then update the docs: go run . docs > DOCS.md")
			return nil
		},
	}

	releaseCmd := &cobra.Command{
		Use:   "release-setup",
		Short: "Add a GoReleaser config and a release workflow to the tool in the current directory",
		Long: `Add the release setup zoidberg init writes to the tool in the current
directory: .goreleaser.yaml, which builds the tool for Linux and macOS with
--version showing the tag, and .github/workflows/release.yml, which tests a
pushed tag such as v1.2.0 and releases it. It adds /dist/ to .gitignore,
leaves the project's own CI alone, and replaces no file.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			tool, err := projectTool(".")
			if err != nil {
				return err
			}
			if err := writeRelease(".", tool); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "created .goreleaser.yaml and .github/workflows/release.yml\nnext: commit them, then release with: git tag v1.0.0 && git push origin v1.0.0")
			return nil
		},
	}

	root.AddCommand(initCmd, newCmd, releaseCmd)
	return root
}

// releaseTag is the tag a release binary was built from, such as v0.3.0.
// The release build sets it with -ldflags "-X main.releaseTag=...";
// other builds leave it empty.
var releaseTag string

// version is the zoidberg version this binary was installed at, for the
// new project's go.mod. A release binary returns its tag. A binary built
// from a checkout returns "": its stamped version (say
// v0.0.0-...-abc123+dirty) may not be published, so the project's go mod
// tidy picks the latest published one instead. Only a build from the module
// cache, such as go install ...@latest, has a Sum.
func version() string {
	if releaseTag != "" {
		return releaseTag
	}
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Path != modulePath || info.Main.Sum == "" {
		return ""
	}
	return info.Main.Version
}

// displayVersion is what zoidberg --version prints: the installed version,
// else the version Go stamped from the checkout.
func displayVersion() string {
	if v := version(); v != "" {
		return v
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "unknown"
}
