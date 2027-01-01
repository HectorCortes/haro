package engine

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/redact"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

const (
	// accessNeeded is the reason of a step that cannot go on without a command, or
	// a folder outside the worktree, that nobody approved.
	accessNeeded  = "access_needed"
	folderMissing = "folder_missing"
	// accessDecided is the reason of a step that can go on after an approval.
	accessDecided = "access_approved"
	// awaitingApproval is how a step with accessNeeded is shown.
	awaitingApproval = "awaiting_approval"
)

// shown returns the public status of a step.
func shown(st store.Step) string {
	if st.Status == failed && st.Reason == accessNeeded {
		return awaitingApproval
	}
	return st.Status
}

// covers reports whether having a includes having b.
func covers(a, b agent.Access) bool {
	if a.Command != "" || b.Command != "" {
		return a.Command == b.Command && !slices.ContainsFunc(b.Parts, func(part string) bool {
			return part != a.Command && !slices.Contains(a.Parts, part)
		})
	}
	return within(b.Path, a.Path) && (a.Mode == agent.Write || b.Mode == agent.Read) &&
		(b.Link == "" || slices.ContainsFunc(a.Paths(), func(p string) bool { return within(b.Link, p) }))
}

func covered(list []agent.Access, a agent.Access) bool {
	return slices.ContainsFunc(list, func(g agent.Access) bool { return covers(g, a) })
}

// access returns the places outside the worktree a step can use, which are the
// ones its definition declares and the ones approved for the execution, and the
// approved commands.
func (s *session) access(ctx context.Context, def *workflow.Step, harness string) ([]agent.Access, error) {
	approved, err := s.st.Approvals(ctx, s.exec.ID)
	if err != nil {
		return nil, err
	}
	var list []agent.Access
	add := func(a agent.Access) {
		if !covered(list, a) {
			list = append(slices.DeleteFunc(list, func(old agent.Access) bool { return covers(a, old) }), a)
		}
	}
	for _, f := range def.Folders {
		path, err := s.expand(f.Path)
		if err != nil {
			return nil, err
		}
		a := place(path, f.Mode)
		if a.Path == filepath.Dir(a.Path) {
			return nil, fail("invalid_workflow", "step %s: folders cannot include the whole disk", def.ID)
		}
		add(a)
	}
	for _, a := range approved {
		if !s.ofAnotherScratch(a.Command, def.ID) {
			add(a.Access)
		}
	}
	return s.agents[harness].Usable(list), nil
}

// expand returns the absolute form of a path written by a person, relative to
// the user's checkout.
func (e *Engine) expand(path string) (string, error) {
	if rest, ok := strings.CutPrefix(filepath.ToSlash(path), "~"); ok && (rest == "" || rest[0] == '/') {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = home + rest
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(e.root, path)
	}
	return filepath.Clean(path), nil
}

// place describes a path by where it really is.
func place(path, mode string) agent.Access {
	a := agent.Access{Path: agent.Real(path), Mode: mode}
	if a.Path != path {
		a.Link = path
	}
	return a
}

// request turns a denied file into what to ask the user for: its folder, or
// only the file when the folder is too much to ask for.
func (s *session) request(a agent.Access, scratch string) (agent.Access, bool) {
	if a.Mode == "" || a.Path == "" || strings.ContainsFunc(a.Path, unicode.IsControl) {
		return a, false
	}
	folder := namesFolder(a)
	if !filepath.IsAbs(a.Path) {
		a.Path = filepath.Join(s.active().Dir, a.Path)
	}
	a = place(filepath.Clean(a.Path), a.Mode)
	if s.ownPlace(a.Path, scratch) || a.Path == filepath.Dir(a.Path) {
		return a, false
	}
	if info, err := os.Stat(a.Path); folder || err == nil && info.IsDir() {
		a.MissingFolder = os.IsNotExist(err)
		return a, true
	}
	home, _ := os.UserHomeDir()
	dir := filepath.Dir(a.Path)
	if within(agent.Real(home), dir) || dir == filepath.Dir(dir) {
		return a, true
	}
	if a.Link != "" {
		// The folder of a link to a file is another place.
		if parent := place(filepath.Dir(a.Link), a.Mode); parent.Path == dir {
			return parent, true
		}
		return a, true
	}
	a.Path = dir
	_, err := os.Stat(dir)
	a.MissingFolder = os.IsNotExist(err)
	return a, true
}

const maxCommand = 16 * 1024

// notApprovable says why the user cannot be asked about a command: they must see
// all of it, and Haro does not keep credentials.
func notApprovable(command string) string {
	switch {
	case len(command) > maxCommand:
		return "too long to approve"
	case strings.ContainsFunc(command, func(c rune) bool {
		return c != '\n' && c != '\t' && (unicode.IsControl(c) || unicode.Is(unicode.Cf, c))
	}):
		return "it has invisible characters, so it cannot be approved"
	case redact.Text(command) != command:
		return "it seems to have a credential, so it cannot be approved"
	}
	return ""
}

// ofAnotherScratch reports whether a command uses the scratch folder of another
// step. That folder is deleted when the step is closed, so the approval of the
// command is only for that step.
func (s *session) ofAnotherScratch(command, step string) bool {
	dir, err := s.scratchDir()
	if err != nil || command == "" {
		return false
	}
	others := strings.ReplaceAll(command, filepath.Join(dir, step), "")
	return strings.Contains(others, dir+string(filepath.Separator))
}

// denied separates what an agent was refused: the actions the project must
// allow, and the places and commands the user can approve. If the agent could finish, it
// did not need what it only tried to read, nor the system's temporary folder, nor
// the user's checkout, which it often reaches for by mistake. Asking again for what it already has would not
// change anything.
func (s *session) denied(harness string, res agent.Result, access []agent.Access, scratch string) (actions []string, places []agent.Access, missing []string, stopped bool) {
	type denial struct {
		text string
		file agent.Access
		ok   bool
	}
	var list []denial
	for _, d := range res.Denials {
		if s.optional(harness, d) {
			continue
		}
		file, ok := res.Denied[d]
		if file.SearchPath != "" {
			base := file.SearchPath
			if !filepath.IsAbs(base) {
				base = filepath.Join(s.active().Dir, base)
			}
			if _, err := os.Stat(base); os.IsNotExist(err) {
				file.Path = filepath.Clean(base) + string(filepath.Separator)
			}
		}
		for _, f := range s.missing(file, access, scratch) {
			list = append(list, denial{d, f, ok})
		}
	}
	for _, one := range list {
		d, file, ok := one.text, one.file, one.ok
		if ok && file.Command != "" {
			why := notApprovable(file.Command)
			if res.ByRule[d] {
				why = "a rule in the settings of " + harness + " denies it"
			} else if covered(access, file) {
				why = "already approved, but the settings of " + harness + " do not allow it"
			}
			if why != "" {
				actions = append(actions, d+" ("+why+")")
				continue
			}
			if !covered(places, file) {
				places = append(places, file)
			}
			stopped = stopped || !res.Finished
			continue
		}
		if ok && res.Finished && filepath.IsAbs(file.Path) {
			real := agent.Real(file.Path)
			byMistake := file.Mode == "" && s.offLimits() != "" && within(real, agent.Real(s.root))
			protected := file.Mode == agent.Read && res.ByRule[d] && s.ownPlace(real, scratch)
			if byMistake || protected {
				continue
			}
		}
		place, ok2 := s.request(file, scratch)
		if !ok || !ok2 {
			if scratch != "" && within(place.Path, agent.Real(scratch)) {
				d += " (in its scratch folder, but " + harness + " protects it or its settings do)"
			}
			actions = append(actions, d)
			continue
		}
		if covered(access, place) {
			if !res.Finished || place.Mode == agent.Write {
				actions = append(actions, d+" (already approved, but "+harness+" protects it or its settings do)")
			}
			continue
		}
		if place.Mode == agent.Read {
			denied := file.Path
			if !filepath.IsAbs(denied) {
				denied = filepath.Join(s.active().Dir, denied)
			}
			dir := place.Path
			if !namesFolder(file) {
				dir = accessFolder(place.Path, agent.Real(denied))
			}
			if _, err := os.Stat(dir); os.IsNotExist(err) {
				if !slices.Contains(missing, dir) {
					missing = append(missing, dir)
				}
				continue
			}
		}
		if !covered(places, place) {
			places = append(slices.DeleteFunc(places, func(old agent.Access) bool { return covers(place, old) }), place)
		}
		if !res.Finished || place.Mode == agent.Write && !res.OnlyRead[d] && !temporary(place.Path, agent.Real(file.Path)) && (s.offLimits() == "" || !within(place.Path, agent.Real(s.root))) {
			stopped = true
		}
	}
	return actions, places, missing, stopped
}

func namesFolder(a agent.Access) bool {
	return len(a.Path) > 0 && os.IsPathSeparator(a.Path[len(a.Path)-1])
}

// accessFolder finds the folder involved even when request kept a file alone
// to avoid asking about the whole disk or the user's home directory.
func accessFolder(asked, denied string) string {
	if info, err := os.Stat(asked); asked == denied && (err != nil || !info.IsDir()) {
		return filepath.Dir(asked)
	}
	return asked
}

// missing separates the paths of a denial that names several, without the ones
// that the agent can already use or that are inside another.
func (s *session) missing(a agent.Access, access []agent.Access, scratch string) []agent.Access {
	paths := append([]string{a.Path}, a.Also...)
	a.Also = nil
	var files, places []agent.Access
	for _, path := range paths {
		file := a
		file.Path = path
		if place, ok := s.request(file, scratch); len(paths) > 1 && ok && !covered(access, place) && !covered(places, place) {
			files, places = append(files, file), append(places, place)
		}
	}
	if len(files) == 0 {
		return []agent.Access{a} // one path, or a denial that asking does not solve
	}
	return files
}

// temporary reports whether what is asked for is the system's temporary folder,
// or only the denied file in it, which is asked for alone when the user's home
// is inside. An agent leaves trials there but never work for the user.
func temporary(asked, denied string) bool {
	asked = accessFolder(asked, denied)
	return asked == agent.Real(os.TempDir()) || runtime.GOOS != "windows" && asked == agent.Real("/tmp")
}

func describeAccess(list []agent.Access) string {
	var texts []string
	for _, a := range list {
		if a.Command != "" {
			texts = append(texts, "run `"+a.Command+"`")
			continue
		}
		verb := "read "
		if a.Mode == agent.Write {
			verb = "read and write "
		}
		if a.Link != "" {
			verb += a.Link + ", which is "
		}
		text := verb + a.Path
		if a.Mode == agent.Write && a.MissingFolder {
			text += " (the folder does not exist yet and would be created)"
		}
		texts = append(texts, text)
	}
	return strings.Join(texts, ", ")
}

// Allow records that the user approved what a step asked for: all of it, or
// only one folder that contains some of it, one of the commands, or both. The
// mode replaces the one asked for a folder, unless it is "".
func (e *Engine) Allow(ctx context.Context, id, step, path, command, mode string) (*StatusView, error) {
	if mode != "" && mode != agent.Read && mode != agent.Write {
		return nil, fail("invalid_argument", "--access must be %q or %q", agent.Read, agent.Write)
	}
	s, err := e.open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer s.close()
	st, def, err := s.step(step)
	if err != nil {
		return nil, err
	}
	if s.exec.Cancelled {
		return nil, s.cancelledError()
	}
	if st.Reason != accessNeeded && st.Reason != accessDecided {
		if def.Consolidator {
			return s.allowConsolidation(ctx, st, def, path, command, mode)
		}
		return nil, fail("invalid_state", "%s is not waiting for an approval", step)
	}
	attempts, err := s.st.Attempts(ctx, id, step)
	if err != nil {
		return nil, err
	}
	last := attempts[len(attempts)-1]
	approve := slices.Clone(last.Access)
	if path != "" || command != "" {
		approve = nil
	}
	if command != "" {
		i := slices.IndexFunc(last.Access, func(a agent.Access) bool { return a.Command == command })
		if i < 0 {
			return nil, fail("invalid_argument", "that is not the exact text of a command that the step asked for: %s", describeAccess(last.Access))
		}
		approve = append(approve, last.Access[i])
	}
	if path != "" {
		if path, err = s.expand(path); err != nil {
			return nil, err
		}
		one := place(path, agent.Read)
		var aliases []agent.Access // other names the agent uses inside it
		asked := false
		for _, a := range last.Access {
			if a.Command == "" && within(a.Path, one.Path) {
				asked = true
				if a.Link != "" {
					aliases = append(aliases, a)
				}
				if a.Mode == agent.Write {
					one.Mode = agent.Write
				}
			}
		}
		if !asked || one.Path == filepath.Dir(one.Path) {
			return nil, fail("invalid_argument", "%s must be a folder that contains something the step asked for: %s", path, describeAccess(last.Access))
		}
		approve = append(append(approve, one), aliases...)
	}
	for i := range approve {
		if mode != "" && approve[i].Command == "" {
			approve[i].Mode = mode
		}
	}
	for i, a := range approve { // the same place can appear with several names
		if slices.ContainsFunc(approve, func(b agent.Access) bool { return a.Command == "" && b.Path == a.Path && b.Mode == agent.Write }) {
			approve[i].Mode = agent.Write
		}
	}
	if s.flow.Compare != nil {
		for _, a := range approve {
			if a.Command == "" && a.Mode == agent.Write {
				return nil, fail("invalid_argument", "in a comparison a candidate cannot be approved to write outside its copy: approve %s to read, or continue without it", a.Path)
			}
		}
	}
	if len(s.agents[last.Harness].Usable(approve)) != len(approve) {
		return nil, fail("invalid_argument", "%s cannot be given exactly that access: OpenCode cannot limit it to reading, and neither CLI can always tell apart names with wildcards. Approve another folder or --access write, or run the step with another agent", last.Harness)
	}
	st.Status, st.Reason = pending, accessDecided
	if err := s.st.Update(ctx, func(tx *store.Tx) {
		for _, a := range approve {
			tx.Approve(id, step, a)
			detail := map[string]any{"path": a.Path, "link": a.Link, "access": a.Mode}
			if a.Command != "" {
				detail = map[string]any{"command": a.Command, "access": a.Mode}
			}
			tx.Event(id, step, "access_approved", detail)
		}
		tx.SaveStep(id, st)
	}); err != nil {
		return nil, err
	}
	return s.view(ctx)
}

// paused returns the attempt of a step that stopped to ask for access, whose
// session can continue.
func (s *session) paused(ctx context.Context, st *store.Step) (*store.Attempt, error) {
	if st.Reason != accessNeeded && st.Reason != accessDecided && st.Reason != folderMissing {
		return nil, nil
	}
	attempts, err := s.st.Attempts(ctx, s.exec.ID, st.ID)
	if err != nil || len(attempts) == 0 || attempts[len(attempts)-1].SessionID == "" {
		return nil, err
	}
	return &attempts[len(attempts)-1], nil
}
