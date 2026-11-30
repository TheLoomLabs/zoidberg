package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/TheLoomLabs/zoidberg/internal/shellquote"
	"github.com/TheLoomLabs/zoidberg/skills"
)

// markerFile is written into every folder `skill install` makes. A folder
// named zoidberg that has it, and whose files still hash to what it says, is
// ours, to update; any other is someone else's, never touched.
const markerFile = ".zoidberg-skill"

const markerHead = "installed by `zoidberg skill install`\n"

// Fixed names next to the target for the new files and the old ones.
const (
	stagingName = ".zoidberg.new"
	oldName     = ".zoidberg.old"
)

// assistant is a coding assistant that reads skills from folders.
type assistant struct {
	name, flag string
	// userSkills and projectSkills are the folders skills go in, under the
	// home folder and under the project.
	userSkills, projectSkills string
	// present are the entries of the home folder whose existence means the
	// assistant is in use there.
	present []string
}

var assistants = []assistant{
	{name: "Claude Code", flag: "claude", userSkills: ".claude/skills", projectSkills: ".claude/skills", present: []string{".claude"}},
	{name: "Codex", flag: "codex", userSkills: ".agents/skills", projectSkills: ".agents/skills", present: []string{".codex", ".agents"}},
}

// skillSource is the files of one install.
type skillSource struct {
	files   fs.FS
	version string
}

type installOptions struct {
	Home, Dir string // the home folder, and the project's folder (--project)
	Project   bool
	Only      []string // assistants named by flag
	DryRun    bool
	Own       skillSource // this command's skill
}

// installSkill puts the skill where each assistant looks, and writes what it
// did, or would do, to w. It returns an error when it refused a folder, so
// the exit code says so.
func installSkill(w io.Writer, o installOptions) error {
	src := o.Own
	targets, err := chooseAssistants(o)
	if err != nil {
		return err
	}
	verb := ""
	if o.DryRun {
		verb = "would be "
	}
	fmt.Fprintf(w, "zoidberg skill: version %s, from this command\n", src.version)
	if o.Project {
		if note := toolVersionNote(o.Dir, src.version); note != "" {
			fmt.Fprintln(w, note)
		}
	}
	refused := 0
	var written []string // the assistants whose folder was installed or updated
	for _, a := range targets {
		base, rel := o.Home, a.userSkills
		if o.Project {
			base, rel = o.Dir, a.projectSkills
		}
		dest := filepath.Join(base, filepath.FromSlash(rel), "zoidberg")
		status, err := plan(dest, src)
		if err != nil {
			return err
		}
		switch {
		case status.refuse != "":
			refused++
			fmt.Fprintf(w, "%s: not installed, %s\n  %s\n  to replace it: rm -r %s, then run this again\n", a.name, status.refuse, dest, shellquote.Join(dest))
			continue
		case status.same:
			fmt.Fprintf(w, "%s: unchanged, already %s\n  %s\n", a.name, src.version, dest)
			continue
		}
		if !o.DryRun {
			if err := writeSkill(dest, src); err != nil {
				return fmt.Errorf("%s: %w", a.name, err)
			}
			written = append(written, a.name)
		}
		if status.old == "" {
			fmt.Fprintf(w, "%s: %sinstalled\n  %s\n", a.name, verb, dest)
		} else {
			fmt.Fprintf(w, "%s: %supdated, %s to %s\n  %s\n", a.name, verb, status.old, src.version, dest)
		}
		if !o.DryRun {
			fmt.Fprintf(w, "  to undo: rm -r %s\n", shellquote.Join(dest))
		}
	}
	if o.DryRun {
		fmt.Fprintln(w, "dry run: nothing was written")
	}
	if refused > 0 {
		return fmt.Errorf("%d of %d folders were left alone (see above)", refused, len(targets))
	}
	if len(written) > 0 {
		fmt.Fprintln(w, findsIt(written))
	}
	return nil
}

// findsIt is the closing line: who finds the skill, and when.
func findsIt(names []string) string {
	if len(names) == 1 {
		return names[0] + " finds it the next time it starts."
	}
	return strings.Join(names, " and ") + " find it the next time they start."
}

// chooseAssistants says which assistants to install for: those named by flag,
// else every one for a project, else those the home folder shows are in use.
func chooseAssistants(o installOptions) ([]assistant, error) {
	var out []assistant
	for _, a := range assistants {
		switch {
		case len(o.Only) > 0:
			if slices.Contains(o.Only, a.flag) {
				out = append(out, a)
			}
		case o.Project:
			out = append(out, a)
		default:
			for _, p := range a.present {
				if _, err := os.Stat(filepath.Join(o.Home, p)); err == nil {
					out = append(out, a)
					break
				}
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("found neither Claude Code nor Codex in your home folder: pass --claude or --codex to install for one anyway")
	}
	return out, nil
}

// planned is what installing at a folder would find there.
type planned struct {
	refuse string // why the folder is left alone, when it is
	old    string // the version of our earlier install, when there is one
	same   bool   // our earlier install is the same files
}

// plan looks at dest without changing it. It uses Lstat throughout: a link
// named zoidberg, or a marker that is a link, is someone else's. A link higher
// up (a skills folder a dotfile manager links) is followed on purpose.
func plan(dest string, src skillSource) (planned, error) {
	fi, err := os.Lstat(dest)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return planned{}, nil
	case err != nil:
		return planned{}, err
	case fi.Mode()&fs.ModeSymlink != 0:
		return planned{refuse: "it is a link, which is not ours"}, nil
	case !fi.IsDir():
		return planned{refuse: "it is a file, which is not ours"}, nil
	}
	notOurs := planned{refuse: "a folder with that name is already there that this command did not make (a copy made by hand?)"}
	mfi, err := os.Lstat(filepath.Join(dest, markerFile))
	if err != nil || !mfi.Mode().IsRegular() {
		return notOurs, nil
	}
	marker, err := os.ReadFile(filepath.Join(dest, markerFile))
	if err != nil || !bytes.HasPrefix(marker, []byte(markerHead)) {
		return notOurs, nil
	}
	have, err := readTree(dest)
	if err != nil {
		return planned{refuse: "it can't be read as the files this command wrote (" + err.Error() + ")"}, nil
	}
	delete(have, markerFile)
	if markerField(marker, "files") != treeHash(have) {
		return planned{refuse: "its files changed after they were installed, so an edit of yours could be lost"}, nil
	}
	want, err := installFiles(src)
	if err != nil {
		return planned{}, err
	}
	delete(want, markerFile)
	return planned{old: markerVersion(marker), same: treeHash(want) == treeHash(have)}, nil
}

func markerVersion(marker []byte) string {
	if v := markerField(marker, "version"); v != "" {
		return v
	}
	return "an earlier version"
}

// markerField is the value of a "name: value" line of a marker.
func markerField(marker []byte, name string) string {
	for line := range strings.SplitSeq(string(marker), "\n") {
		if v, ok := strings.CutPrefix(line, name+": "); ok {
			return v
		}
	}
	return ""
}

// treeHash is a hash of the files, by path and content, without the marker.
func treeHash(files map[string][]byte) string {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	h := sha256.New()
	for _, p := range paths {
		fmt.Fprintf(h, "%s\x00%d\x00", p, len(files[p]))
		h.Write(files[p])
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// installFiles is the files of an install, by slash path, with the marker.
func installFiles(src skillSource) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := fs.WalkDir(src.files, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		b, err := fs.ReadFile(src.files, p)
		files[p] = b
		return err
	})
	if err != nil {
		return nil, err
	}
	if _, ok := files["SKILL.md"]; !ok {
		return nil, errors.New("the skill has no SKILL.md")
	}
	files[markerFile] = fmt.Appendf(nil, "%sversion: %s\nfiles: %s\n", markerHead, src.version, treeHash(files))
	return files, nil
}

// readTree reads the regular files under dir, by slash path. A link or any
// other kind of entry makes it fail: our folder holds files only.
func readTree(dir string) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		rel, _ := filepath.Rel(dir, p)
		b, err := os.ReadFile(p)
		files[filepath.ToSlash(rel)] = b
		return err
	})
	return files, err
}

// writeSkill makes dest hold the skill: it builds the files next to dest and
// moves them into place, keeping the old folder until the new one is there. A
// leftover of an earlier run that failed is removed first, only when it holds
// our marker.
func writeSkill(dest string, src skillSource) error {
	files, err := installFiles(src)
	if err != nil {
		return err
	}
	parent := filepath.Dir(dest)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	stage, old := filepath.Join(parent, stagingName), filepath.Join(parent, oldName)
	for _, leftover := range []string{stage, old} {
		lfi, err := os.Lstat(leftover)
		if err != nil {
			continue
		}
		if lfi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s is in the way and is not ours (a link): move it, then run this again", leftover)
		}
		if mfi, err := os.Lstat(filepath.Join(leftover, markerFile)); err != nil || !mfi.Mode().IsRegular() {
			return fmt.Errorf("%s is in the way and is not ours: move it, then run this again", leftover)
		}
		if err := os.RemoveAll(leftover); err != nil {
			return err
		}
	}
	if err := os.Mkdir(stage, 0o755); err != nil {
		return err
	}
	staged := true
	defer func() {
		if staged {
			os.RemoveAll(stage)
		}
	}()
	for p, b := range files {
		f := filepath.Join(stage, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(f, b, 0o644); err != nil {
			return err
		}
	}
	hadOld := false
	if _, err := os.Lstat(dest); err == nil {
		hadOld = true
		if err := renameFile(dest, old); err != nil {
			return err
		}
	}
	if err := renameFile(stage, dest); err != nil {
		if hadOld {
			os.Rename(old, dest)
		}
		return err
	}
	staged = false
	if hadOld {
		return os.RemoveAll(old)
	}
	return nil
}

// renameFile moves a folder; a test replaces it to make a move fail.
var renameFile = os.Rename

// ownSkill is this command's skill: the files embedded in it.
func ownSkill() skillSource {
	sub, err := fs.Sub(skills.FS, "zoidberg")
	if err != nil {
		panic(err) // the embedded folder is part of the build
	}
	return skillSource{files: sub, version: displayVersion()}
}

// lastWithoutSkillInstall is the newest release that has no `skill install`:
// v0.13.0 is the latest tag and this command came after it. A tool on that
// version or older has no command to run for its skill.
var lastWithoutSkillInstall = [3]int{0, 13, 0}

var releaseVersion = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)(-.*)?$`)

// toolVersionNote says so when the tool in dir requires another zoidberg
// version than this command's, and what to run for the skill of that one. It
// reads the require line of go.mod: no network, no go command.
func toolVersionNote(dir, own string) string {
	mod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return ""
	}
	var tool string
	replaced := false
	for line := range strings.SplitSeq(string(mod), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && (f[0] == "require" || f[0] == "replace") {
			f = f[1:]
		}
		switch {
		case len(f) >= 2 && f[0] == modulePath && strings.Contains(line, "=>"):
			replaced = true
		case len(f) >= 2 && f[0] == modulePath:
			tool = f[1]
		}
	}
	// A tool that builds zoidberg from a local folder has no version to name.
	if tool == "" || tool == own || replaced {
		return ""
	}
	t, tok := parseVersion(tool)
	o, ook := parseVersion(own)
	if tok && slices.Compare(t[:], lastWithoutSkillInstall[:]) <= 0 {
		return fmt.Sprintf("The tool here requires zoidberg %s, which is older than this command and has no `skill install`, so there is no command to get its skill. This is the skill of %s: it works with that tool (it tells the assistant to upgrade the tool when a command is missing), or upgrade the tool: go get %s@latest.", tool, own, modulePath)
	}
	if tok && ook && slices.Compare(t[:], o[:]) > 0 {
		return fmt.Sprintf("The tool here requires zoidberg %s, newer than this command (%s). This is the skill of %s: upgrade this command first (go install %s/cmd/zoidberg@latest), then run this again.", tool, own, own, modulePath)
	}
	return fmt.Sprintf("The tool here requires zoidberg %s; this is the skill of %s. To install the skill of %s instead, run:\n  go run %s/cmd/zoidberg@%s skill install --project", tool, own, tool, modulePath, tool)
}

// parseVersion reads major.minor.patch of a release or pseudo-version.
func parseVersion(v string) ([3]int, bool) {
	m := releaseVersion.FindStringSubmatch(v)
	if m == nil {
		return [3]int{}, false
	}
	var out [3]int
	for i := range out {
		out[i], _ = strconv.Atoi(m[i+1])
	}
	return out, true
}

func skillCommand() *cobra.Command {
	skill := &cobra.Command{
		Use:   "skill",
		Short: "The zoidberg skill for coding assistants",
	}
	var project, dryRun, claude, codex bool
	install := &cobra.Command{
		Use:   "install",
		Short: "Put the zoidberg skill where Claude Code and Codex find it",
		Long: `Put the zoidberg skill where Claude Code and Codex find it the next time they
start. Then describe a procedure in plain words and the assistant writes it as
a zoidberg tool.

It copies the skill, the one that came with this command, to
~/.claude/skills/zoidberg for Claude Code and to ~/.agents/skills/zoidberg for
Codex: for each of them that you use (their folder in your home folder
exists), or the ones --claude and --codex name. With --project it copies to
.claude/skills/zoidberg and .agents/skills/zoidberg in the current folder
instead, for both, so a team can commit it; inside a tool that requires
another zoidberg version, it says so, and what to run for that version's skill
when that version has this command.

Run it again after upgrading zoidberg: a folder it made is replaced. A folder
named zoidberg that it did not make, or one of its own that was edited since,
is never touched: it says so, and how to replace it. It prints what it did and
how to undo it.

It exits 0 when it did what it was asked, and 1 for any error, including a
folder it left alone, as every zoidberg command does.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			home, err := os.UserHomeDir()
			if err != nil && !project {
				return err
			}
			dir, err := os.Getwd()
			if err != nil {
				return err
			}
			var only []string
			if claude {
				only = append(only, "claude")
			}
			if codex {
				only = append(only, "codex")
			}
			return installSkill(cmd.OutOrStdout(), installOptions{
				Home: home, Dir: dir, Project: project, Only: only, DryRun: dryRun, Own: ownSkill(),
			})
		},
	}
	install.Flags().BoolVar(&project, "project", false, "install in the current folder (.claude/skills and .agents/skills), for both assistants, instead of in your home folder")
	install.Flags().BoolVar(&claude, "claude", false, "install for Claude Code, even if its folder isn't in your home folder")
	install.Flags().BoolVar(&codex, "codex", false, "install for Codex, even if its folder isn't in your home folder")
	install.Flags().BoolVar(&dryRun, "dry-run", false, "say what it would do and write nothing")
	skill.AddCommand(install)
	return skill
}
