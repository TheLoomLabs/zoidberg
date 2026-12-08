// Command zoidberg makes a new tool, adds actions to it and sets up its releases.
// The guide is https://github.com/TheLoomLabs/zoidberg/blob/main/docs/getting-started.md.
// In short:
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
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"slices"
	"strings"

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
	var private, releasePrivate []string
	initCmd := &cobra.Command{
		Use:   "init <tool>",
		Short: "Create a new tool project in ./<tool>",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			tool := args[0]
			if module == "" {
				module = tool
			}
			repos, err := privateRepos(private)
			if err != nil {
				return err
			}
			if err := initProject(tool, project{Tool: tool, Module: module, Version: version(), Replace: replace, Private: repos}); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "created %s\nnext: cd %s && go mod tidy\nthen add an action: zoidberg new <system> <resource> <action>\nor let Claude Code or Codex write it from a description: zoidberg skill install\n", tool, tool)
			if len(repos) > 0 {
				privateNext(cmd.OutOrStdout(), repos)
			}
			// Go wants the dot in the first element of the path: acme/ops.v2 has none, as ops has none.
			if first, _, _ := strings.Cut(module, "/"); !strings.Contains(first, ".") {
				fmt.Fprintf(cmd.OutOrStdout(), "note: the module path %q has no dot, so another module can't import it and go install can't fetch it; if the tool will be shared that way, set one now: cd %s && go mod edit -module github.com/you/%s\n", module, tool, tool)
			}
			return nil
		},
	}
	initCmd.Flags().StringVar(&module, "module", "", "Go module path (default <tool>)")
	initCmd.Flags().StringArrayVar(&private, "private", nil, "a private module the tool imports, as written in go.mod, such as github.com/acme-consulting/steps (repeatable; one owner): the workflows get a step that gives git a token for it")
	initCmd.Flags().StringVar(&replace, "replace", "", "build against the zoidberg checkout in this directory, not a published version")

	var from string
	var notes bool
	var secrets []string
	newCmd := &cobra.Command{
		Use:   "new <system> <resource> <action> [--from runbook.md|script.sh]",
		Short: "Add an action to the tool in the current directory: a stub, or one made from a runbook or a shell script",
		Long: `Add an action to the tool in the current directory. Without --from it is a
stub whose one step fails until you write the steps.

With --from, the action is made from a Markdown runbook: one manual step for
each step of the runbook, each showing the runbook's text, so the tool walks
an operator through the runbook, records who confirmed each step and resumes
after an interruption. Replace the manual steps with automated ones one at a
time. The steps are the runbook's numbered list, every numbered item that is
not nested under another, with the text after it up to the next item or
heading, code blocks included. A runbook with no numbered list is split at
its top-level headings: the shallowest level, or the next one down when one
title stands above all the others (level 1 headings are titles and
sections, not steps, when level 2 headings exist). Text that is in no step, such as an
introduction or a rollback section, goes in front of the next step's
instruction, or at the end of the last. Nothing in the runbook is run. Check the
instructions for secrets before committing them.

With --from a shell script (a .sh or .bash file, or one that starts with #! and
a shell), the action has one step for each command of it, each running that
command in the shell the script names. A whole if, for, while or case block is one
step. Lines that set state (set, cd, export, assignments, functions, source) are
not steps: each step gets the ones above it. A variable the script reads and never
sets becomes a parameter, and $1, $2 become --arg1, --arg2; one that looks like a
credential stays in the environment, unless --secret NAME asks for it as a parameter that takes a secret reference. The steps have no checks yet: lint lists them.
A value made by a command (ID=$(create)), trap, exec, read and an exit in the middle
are refused, since each step runs in a shell of its own. Nothing in the script is
run. Check the draft for secrets before committing it.`,
		Args: cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := action{System: args[0], Resource: args[1], Name: args[2]}
			if len(secrets) > 0 && !cmd.Flags().Changed("from") {
				return errors.New("--secret needs --from a script")
			}
			if cmd.Flags().Changed("from") {
				if from == "" {
					return errors.New("--from needs the runbook's file name")
				}
				if err := checkAction(a); err != nil {
					return err
				}
				head, err := readFrom(from, 4096)
				if err != nil {
					return err
				}
				isScript, err := fromKind(from, head)
				if err != nil {
					return err
				}
				if isScript {
					if a.Script, err = readScript(from); err != nil {
						return err
					}
					if err := a.Script.applySecrets(secrets); err != nil {
						return err
					}
				} else if len(secrets) > 0 {
					return errors.New("--secret is for a script: a runbook has no variables")
				} else if a.Runbook, err = readRunbook(from); err != nil {
					return err
				}
			}
			file, existing, err := newAction(".", a)
			if err != nil {
				return err
			}
			switch {
			case existing:
				fmt.Fprintf(cmd.OutOrStdout(), "registered existing %s in %s\n", file, registry)
			case a.Runbook != nil:
				fmt.Fprintf(cmd.OutOrStdout(), "created %s with %s from %s and updated %s\n", file, plural(len(a.Runbook.Steps), "manual step"), from, registry)
			case a.Script != nil:
				fmt.Fprintf(cmd.OutOrStdout(), "created %s with %s from %s and updated %s\n", file, plural(len(a.Script.Steps), "step"), from, registry)
			default:
				fmt.Fprintf(cmd.OutOrStdout(), "created %s and updated %s\n", file, registry)
			}
			if a.Script != nil && !existing {
				if notes {
					printScriptNotes(cmd.OutOrStdout(), a.Script)
				} else {
					printScriptSummary(cmd.OutOrStdout(), a.Script, "new --notes")
				}
			} else if a.Runbook != nil && !existing {
				fmt.Fprintln(cmd.OutOrStdout(), "next: check the instructions for anything that must not be committed, then update the docs: go run . docs > DOCS.md")
			} else {
				fmt.Fprintln(cmd.OutOrStdout(), "next: write its steps, then update the docs: go run . docs > DOCS.md")
			}
			return nil
		},
	}
	newCmd.Flags().BoolVar(&notes, "notes", false, "with --from a script: print every note about the action made, not only what needs a look before a run")
	newCmd.Flags().StringArrayVar(&secrets, "secret", nil, "with --from a script: make this variable a parameter that takes a secret reference such as env:NAME (its default), never the secret; repeat for more")
	newCmd.Flags().StringVar(&from, "from", "", "make the action from this Markdown runbook (manual steps) or shell script (a step for each command)")

	releaseCmd := &cobra.Command{
		Use:   "release-setup",
		Short: "Add a GoReleaser config and a release workflow to the tool in the current directory",
		Long: `Add the release setup zoidberg init writes to the tool in the current
directory: .goreleaser.yaml, which builds the tool for Linux and macOS with
--version showing the tag, and .github/workflows/release.yml, which tests a
pushed tag such as v1.2.0 and releases it. It adds /dist/ to .gitignore,
leaves the project's own CI alone (except for --private, below), and replaces no
file.

With --private, the tool's workflows (ci.yml and release.yml) get the step
that gives git a token for its private modules, in place: added where there is
none, or replaced when the step is the one zoidberg writes, whatever list it
had. Nothing else in a workflow changes. A workflow where the step was edited by
hand, or that has no setup-go step to put it before, is not changed, nor is any
other file: the error shows the step to paste. Give every private module each
time, since the list replaces the step's; a shorter list removes a module.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			tool, err := projectTool(".")
			if err != nil {
				return err
			}
			repos, err := privateRepos(releasePrivate)
			if err != nil {
				return err
			}
			if err := checkPrivateCase(".", repos); err != nil {
				return err
			}
			// --private gives the workflows that exist the step, in place; the
			// release files that don't exist are written as before, with it.
			var edits []privateEdit
			if len(repos) > 0 {
				if edits, err = planPrivate(".", repos); err != nil {
					return err
				}
			}
			if _, err := os.Stat(".github/workflows/release.yml"); err == nil && len(repos) > 0 {
				changed, err := applyPrivate(".", edits)
				if err != nil {
					return err
				}
				if len(changed) == 0 {
					// Nothing to commit: only the secret is left to say.
					fmt.Fprintf(cmd.OutOrStdout(), "the workflows already give git a token for %s; nothing to change\n", strings.Join(repos, ", "))
					fmt.Fprintf(cmd.OutOrStdout(), "next: check that the tool's GitHub repository has the secret %s: a token with read-only access to %s\n", privateSecret, strings.Join(repos, ", "))
					return nil
				}
				printPrivateEdits(cmd.OutOrStdout(), changed, repos)
				fmt.Fprintf(cmd.OutOrStdout(), "next: commit the workflows, and in the tool's GitHub repository add the secret %s: a token with read-only access to %s\n", privateSecret, strings.Join(repos, ", "))
				return nil
			}
			if err := writeRelease(".", tool, repos); err != nil {
				return err
			}
			if changed, err := applyPrivate(".", edits); err != nil {
				return err
			} else if len(changed) > 0 {
				printPrivateEdits(cmd.OutOrStdout(), changed, repos)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "created .goreleaser.yaml and .github/workflows/release.yml\nnext: commit them, then release with: git tag v1.0.0 && git push origin v1.0.0")
			if len(repos) > 0 {
				privateNext(cmd.OutOrStdout(), repos)
			}
			return nil
		},
	}

	releaseCmd.Flags().StringArrayVar(&releasePrivate, "private", nil, "a private module the tool imports, as written in go.mod, such as github.com/acme-consulting/steps (repeatable; one owner; give all of them, since the list replaces the step's): the workflows get a step that gives git a token for it, added or updated in place")

	root.AddCommand(initCmd, newCmd, recordCmd(), releaseCmd, skillCommand())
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

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// printPrivateEdits says what each workflow's step covers now and, when it
// replaced a step, what it covered: the list given replaces the old one.
func printPrivateEdits(w io.Writer, edits []privateEdit, repos []string) {
	for _, e := range edits {
		switch {
		case e.was == nil:
			fmt.Fprintf(w, "updated %s: added the step \"Access to private modules\" for %s\n", e.name, strings.Join(repos, ", "))
		case slices.Equal(e.was, repos):
			// The steps it had cover the same list: what changed is a job that had none.
			fmt.Fprintf(w, "updated %s: added the step \"Access to private modules\" to a job that had none; the others already cover %s\n", e.name, strings.Join(repos, ", "))
		default:
			fmt.Fprintf(w, "updated %s: the step \"Access to private modules\" covers %s (it covered %s; the list given replaces the old one)\n", e.name, strings.Join(repos, ", "), strings.Join(e.was, ", "))
		}
	}
}

// privateNext says what a tool with private modules needs besides its
// workflows: the secret in CI.
func privateNext(w io.Writer, repos []string) {
	fmt.Fprintf(w, "and in the tool's GitHub repository add the secret %s: a token with read-only access to %s\n", privateSecret, strings.Join(repos, ", "))
}
