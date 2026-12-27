package tools

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/SAP/astonish/pkg/skills"
)

// BotSkillsDir is the workspace folder holding a Bot's own skills, one
// folder per skill with a SKILL.md: skills/<name>/SKILL.md.
const BotSkillsDir = "skills"

// BotMemoryFile is the Bot's memory, injected into every Employee turn.
const BotMemoryFile = "MEMORY.md"

// BotMemoryMaxBytes bounds MEMORY.md: that is how much of it the Employee
// sees each turn, so a save that would grow it past this is refused.
const BotMemoryMaxBytes = 12 * 1024

// BotWorkspace is the Bot's computer as the tools see it. Paths are relative
// to the workspace. Implemented by the API layer for Bot turns only.
type BotWorkspace interface {
	// ReadFile returns the file (at most max bytes); ok is false when it
	// does not exist.
	ReadFile(ctx context.Context, rel string, max int) (content string, ok bool, err error)
	// WriteFile replaces the file, creating its folders.
	WriteFile(ctx context.Context, rel, content string) error
	// ListFiles returns the regular files below dir (relative to dir).
	ListFiles(ctx context.Context, dir string, max int) ([]string, error)
}

type botWorkspaceKey struct{}

// WithBotWorkspace marks ctx as a Bot turn whose memory and skills live in ws.
func WithBotWorkspace(ctx context.Context, ws BotWorkspace) context.Context {
	if ws == nil {
		return ctx
	}
	return context.WithValue(ctx, botWorkspaceKey{}, ws)
}

// BotWorkspaceFromContext returns the Bot workspace of a Bot turn, or nil.
func BotWorkspaceFromContext(ctx context.Context) BotWorkspace {
	if ctx == nil {
		return nil
	}
	ws, _ := ctx.Value(botWorkspaceKey{}).(BotWorkspace)
	return ws
}

// botMemorySectionRe matches a "## heading" line of MEMORY.md.
var botMemorySectionRe = regexp.MustCompile(`(?m)^## +(.+?)\s*$`)

// botMemorySection returns the body of the "## category" section of memory
// (trimmed) and whether the section exists.
func botMemorySection(memory, category string) (string, bool) {
	category = strings.TrimSpace(strings.ReplaceAll(category, "\n", " "))
	locs := botMemorySectionRe.FindAllStringSubmatchIndex(memory, -1)
	for i, loc := range locs {
		if !strings.EqualFold(strings.TrimSpace(memory[loc[2]:loc[3]]), category) {
			continue
		}
		end := len(memory)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		return strings.TrimSpace(memory[loc[1]:end]), true
	}
	return "", false
}

// mergeBotMemory adds content under the "## category" section of memory: it
// appends to an existing section (or replaces it when overwrite is set) and
// otherwise adds the section at the end.
func mergeBotMemory(memory, category, content string, overwrite bool) string {
	category = strings.TrimSpace(strings.ReplaceAll(category, "\n", " "))
	content = strings.TrimSpace(content)
	if strings.TrimSpace(memory) == "" {
		memory = "# Memory\n\nLasting facts and preferences I learned (newest last).\n"
	}
	locs := botMemorySectionRe.FindAllStringSubmatchIndex(memory, -1)
	for i, loc := range locs {
		if !strings.EqualFold(strings.TrimSpace(memory[loc[2]:loc[3]]), category) {
			continue
		}
		bodyStart, bodyEnd := loc[1], len(memory)
		if i+1 < len(locs) {
			bodyEnd = locs[i+1][0]
		}
		body := strings.TrimSpace(memory[bodyStart:bodyEnd])
		if overwrite || body == "" {
			body = content
		} else {
			body += "\n" + content
		}
		rest := strings.TrimLeft(memory[bodyEnd:], "\n")
		out := strings.TrimRight(memory[:bodyStart], "\n") + "\n" + body + "\n"
		if rest != "" {
			out += "\n" + rest
		}
		return out
	}
	return strings.TrimRight(memory, "\n") + "\n\n## " + category + "\n" + content + "\n"
}

// botMemorySave writes a memory_save into the Bot's MEMORY.md.
func botMemorySave(ctx context.Context, ws BotWorkspace, args MemorySaveArgs, content string, redactCount int) (MemorySaveResult, error) {
	category := args.Category
	if kind := strings.TrimSpace(args.Kind); kind != "" {
		category = kind + ": " + category
	}
	unlock := lockBotMemory(ws)
	defer unlock()
	current, _, err := ws.ReadFile(ctx, BotMemoryFile, BotMemoryMaxBytes*4)
	if err != nil {
		return MemorySaveResult{}, fmt.Errorf("read the Bot's %s: %w", BotMemoryFile, err)
	}
	next := mergeBotMemory(current, category, content, args.Overwrite)
	if len(next) > BotMemoryMaxBytes {
		return MemorySaveResult{Saved: false, Message: fmt.Sprintf(
			"Not saved: %s would be %d bytes, over its %d-byte limit (that is all you see of it each turn). "+
				"Condense it first: rewrite a section with overwrite=true, or edit %s with the file tools.",
			BotMemoryFile, len(next), BotMemoryMaxBytes, BotMemoryFile)}, nil
	}
	if err := ws.WriteFile(ctx, BotMemoryFile, next); err != nil {
		return MemorySaveResult{}, fmt.Errorf("write the Bot's %s: %w", BotMemoryFile, err)
	}
	msg := fmt.Sprintf("Saved to the Bot's memory (%s) under '%s'", BotMemoryFile, strings.TrimSpace(category))
	if redactCount > 0 {
		msg += fmt.Sprintf(" (%d credential value(s) auto-replaced with {{CREDENTIAL:...}} placeholders)", redactCount)
	}
	return MemorySaveResult{Saved: true, Message: msg}, nil
}

// BotSkill is one of a Bot's own skills: skills/<Dir>/SKILL.md.
type BotSkill struct {
	Name        string
	Description string
	Dir         string // folder name under skills/
}

// botSkillMaxFiles bounds how many files of one skill are listed.
const botSkillMaxFiles = 400

// ListBotSkills returns the Bot's own skills (every skills/<dir>/SKILL.md with
// valid frontmatter; a skill without frontmatter is named after its folder).
func ListBotSkills(ctx context.Context, ws BotWorkspace) ([]BotSkill, error) {
	files, err := ws.ListFiles(ctx, BotSkillsDir, 2000)
	if err != nil {
		return nil, err
	}
	var out []BotSkill
	seen := map[string]bool{}
	for _, f := range files {
		dir, file, ok := strings.Cut(f, "/")
		if !ok || file != "SKILL.md" || seen[strings.ToLower(dir)] {
			continue
		}
		seen[strings.ToLower(dir)] = true
		s := BotSkill{Name: dir, Dir: dir}
		if body, ok, err := ws.ReadFile(ctx, BotSkillsDir+"/"+dir+"/SKILL.md", maxSkillFileBytes); err == nil && ok {
			if parsed, perr := skills.ParseSkillFile(dir+"/SKILL.md", []byte(body)); perr == nil {
				s.Name, s.Description = parsed.Name, parsed.Description
			}
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

// botSkillLookup resolves name among the Bot's own skills. found is false when
// the Bot has no skill of that name (the platform lookup then applies).
func botSkillLookup(ctx context.Context, ws BotWorkspace, name string, args SkillLookupArgs) (SkillLookupResult, bool) {
	list, err := ListBotSkills(ctx, ws)
	if err != nil {
		return SkillLookupResult{}, false
	}
	var hit *BotSkill
	for i := range list {
		if strings.EqualFold(list[i].Name, name) || strings.EqualFold(list[i].Dir, name) {
			hit = &list[i]
			break
		}
	}
	if hit == nil {
		return SkillLookupResult{}, false
	}
	root := BotSkillsDir + "/" + hit.Dir
	result := SkillLookupResult{Name: hit.Name, Description: hit.Description, Directory: root}
	if filePath := requestedFile(args); filePath != "" {
		cleaned, err := cleanSkillRelativePath(filePath)
		if err != nil {
			result.Error = err.Error()
			return result, true
		}
		body, ok, err := ws.ReadFile(ctx, root+"/"+cleaned, maxSkillFileBytes+1)
		switch {
		case err != nil:
			result.Error = fmt.Sprintf("failed to load file %q from skill %q: %v", cleaned, hit.Name, err)
		case !ok:
			result.Error = fmt.Sprintf("file %q not found in skill %q (the Bot's skill folder is %s)", cleaned, hit.Name, root)
		case len(body) > maxSkillFileBytes:
			result.Error = fmt.Sprintf("file %q exceeds the %dKiB skill file limit; read it with read_file in parts (offset/limit) from %s", cleaned, maxSkillFileBytes/1024, root+"/"+cleaned)
		default:
			result.File, result.Content = cleaned, body
		}
		return result, true
	}
	body, _, err := ws.ReadFile(ctx, root+"/SKILL.md", maxSkillFileBytes)
	if err != nil {
		result.Error = fmt.Sprintf("failed to load skill %q: %v", hit.Name, err)
		return result, true
	}
	result.Content = body
	if parsed, perr := skills.ParseSkillFile(root+"/SKILL.md", []byte(body)); perr == nil {
		result.Content = parsed.Content
	}
	if files, err := ws.ListFiles(ctx, root, botSkillMaxFiles); err == nil {
		sort.Strings(files)
		result.Files = files
		result.FilesManifest = map[string][]string{}
		for _, f := range files {
			dir, base := "", f
			if i := strings.LastIndex(f, "/"); i >= 0 {
				dir, base = f[:i], f[i+1:]
			}
			result.FilesManifest[dir] = append(result.FilesManifest[dir], base)
		}
	}
	return result, true
}
