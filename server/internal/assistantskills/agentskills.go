package assistantskills

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The extensions' skills for Agents (skills[].agents, docs/extensions/extensions.md "Skills for Agents on every
// computer", #16265): the manager sends them to every computer (agent.skills.apply), the node keeps them in the store
// below the Agents' plugin root, and WritePlugin puts them in the plugin beside the built-in ones. The store is
// changed in place, one skill at a time, so no session ever loads it: a session loads a version of the plugin, which is
// written once and never changed (agentplugin.go). Every skill there is checked against its ProgramSkillDigest when it
// arrives and again when a version is built from it, so what an Agent loads is byte for byte what the manager sent.

// agentSkillsStore is the store's directory under the plugin root. prunePlugins leaves it: it is not a version's name.
const agentSkillsStore = "extension-skills"

// agentPluginSkill is one extension skill as a version of the plugin holds it: kept in the store and checked.
type agentPluginSkill struct {
	name, plugin, digest string
	files                map[string][]byte // slash path inside the skill → contents, the store's stamp left out
}

// ApplyAgentSkills makes the store under the plugin root hold exactly skills, as ApplyPlugins does with every skill held
// to its ProgramSkillDigest, then, once it lacks none of them, writes the plugin version they make (WritePlugin). need
// are the skills listed without files that are not here (or whose copy here no longer hashes to its digest); skipped
// names those whose files did not check, which stay as they were, the others applied all the same; err is a failure
// that stopped it (the skills refused before any change, or the plugin not written).
//
// A manager's round is one call with every digest, then one call per skill the store lacks, with its files: the
// plugin is written only by the call that leaves nothing needed, so a round makes one version, not one per skill, and
// the versions kept (pluginKeep) are the ones sessions started with. Until then the current version stays as it was.
func ApplyAgentSkills(root string, skills []PluginSkill) (need []string, skipped, err error) {
	release, err := holdPlugin(root)
	if err != nil {
		return nil, nil, err
	}
	defer release()
	store := filepath.Join(root, agentSkillsStore)
	if err := ownRoot(store); err != nil { // a link there is not the node's: never written through
		return nil, nil, err
	}
	need, skipped, err = applyPlugins(store, skills, true)
	if err != nil || len(need) > 0 {
		return need, skipped, err
	}
	// The version is built from the store as it is now: every skill is checked again there (keptAgentSkills), so a
	// skill that does not hash to its digest never goes in.
	return need, skipped, writePlugin(root)
}

// CheckPluginSkillFiles says whether a computer takes files (slash path → contents) as skill name's: every path one it
// may write, no two the same once case and Unicode form are folded. A skill it would not take makes the computer refuse
// the whole call, so the manager leaves it out before sending.
func CheckPluginSkillFiles(name string, files map[string][]byte) error {
	_, err := validatePluginSkillFiles(PluginSkill{Name: name, Files: files})
	return err
}

// AgentSkillNames are the extension skills the current plugin under root holds (for doctor and tests).
func AgentSkillNames(root string) []string {
	var out []string
	for _, s := range keptAgentSkills(root) {
		out = append(out, s.name)
	}
	return out
}

// keptAgentSkills are the store's skills that go into the plugin, in name order: each with its stamp, a ProgramSkillDigest
// its files hash to, and a name no built-in keeps for itself (the built-in wins unless it yields to an extension,
// yieldsToExtension, as in the assistant's directory). A skill that fails any of it is left out, not repaired here:
// the manager's next agent.skills.apply asks for it again (copyHashesTo).
func keptAgentSkills(root string) []agentPluginSkill {
	store := filepath.Join(root, agentSkillsStore)
	if !isCopy(store) {
		return nil
	}
	builtins := builtinNames()
	var out []agentPluginSkill
	for _, name := range pluginNames(store) {
		if !yieldsToExtension(name) && containsFolded(builtins, name) {
			continue
		}
		at := filepath.Join(store, name)
		stamp, ok := readPluginStamp(at)
		if !ok {
			continue
		}
		plugin, digest, ok := strings.Cut(stamp, " ")
		if !ok || !validStampField(plugin) || !strings.HasPrefix(digest, programDigestPrefix) {
			continue
		}
		files, ok := copyFiles(at)
		if !ok || ProgramSkillDigest(files) != digest {
			continue
		}
		out = append(out, agentPluginSkill{name: name, plugin: plugin, digest: digest, files: files})
	}
	slices.SortFunc(out, func(a, b agentPluginSkill) int { return strings.Compare(a.name, b.name) })
	return out
}

// agentPluginVersion names the plugin version that holds the built-ins and skills: the built-ins' version alone when
// there are no extension skills (so a node without any keeps the plugin it always had), otherwise 12 hex digits of
// the ProgramSkillDigest of the built-ins' version and each skill's name, extension and digest.
func agentPluginVersion(skills []agentPluginSkill) string {
	if len(skills) == 0 {
		return builtinVersion()
	}
	parts := map[string][]byte{"builtin": []byte(builtinVersion())}
	for _, s := range skills {
		parts["skills/"+s.name] = []byte(s.plugin + " " + s.digest)
	}
	return ProgramSkillDigest(parts)[len(programDigestPrefix):][:12]
}

// copyFiles reads a skill's copy at: every file below it by slash path, the stamp left out. false when the copy is
// not a directory of its own, or holds anything but directories and regular files (a link).
func copyFiles(at string) (map[string][]byte, bool) {
	if !isCopy(at) {
		return nil, false
	}
	files := map[string][]byte{}
	ok := true
	_ = filepath.WalkDir(at, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			ok = false
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			ok = false
			return fs.SkipAll
		}
		rel, _ := filepath.Rel(at, p)
		rel = filepath.ToSlash(rel)
		if rel == pluginStamp {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			ok = false
			return err
		}
		files[rel] = b
		return nil
	})
	return files, ok
}

// copyHashesTo says whether the skill's copy at hashes to digest, a ProgramSkillDigest.
func copyHashesTo(at, digest string) bool {
	files, ok := copyFiles(at)
	return ok && strings.HasPrefix(digest, programDigestPrefix) && ProgramSkillDigest(files) == digest
}

// ValidPluginSkillName says whether name may name a plugin skill on a computer (a single safe path segment): a set
// with one that is not is refused as a whole there, so the manager leaves such a skill out before sending.
func ValidPluginSkillName(name string) bool { return validPluginSkillName(name) }

// PluginSkillKey is name as a computer tells skill names apart (case and Unicode form folded): two skills of a set
// with the same key are refused there, so the manager keeps the first.
func PluginSkillKey(name string) string { return foldPathKey(name) }

// skillExecutable says whether a file of an extension's skill (slash path inside it) is written executable, as
// stagePluginSkill writes it: scripts and programs.
func skillExecutable(rel string) bool {
	return strings.HasSuffix(rel, ".sh") || strings.HasPrefix(rel, "scripts/") || strings.HasPrefix(rel, "bin/")
}
