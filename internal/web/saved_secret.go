package web

import (
	"regexp"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/mask"
	"github.com/culiops/culibox/internal/secretshape"
)

// The secret check of saved prompts: the shapes secretshape and mask know, and
// those a person types into a command. It only warns (for a name it refuses), so
// it may take a word for a secret, but not a variable, which is the right way to
// write one.

const shellVar = `\$(?:[A-Za-z_][A-Za-z0-9_]*|\{[A-Za-z_][A-Za-z0-9_]*\})`

var (
	// savedVarValue is a value that is a variable and nothing else.
	savedVarValue = regexp.MustCompile(`(?i)([:=][ \t]*|\b(?:bearer|basic)[ \t]+)["']?` + shellVar + "[\"']?([\\s;&|),}\\]\"'`]|$)")
	// savedCmdValue is the start of a value that a command prints. What the
	// command holds is checked like any other text.
	savedCmdValue = regexp.MustCompile("([:=][ \\t]*[\"']?)(\\$\\(|`)")
	savedURLVar   = regexp.MustCompile(`://(?:[^/?#\s"'\\<>:@]*:)?` + shellVar + `@`)

	savedAuthHeader = regexp.MustCompile("(?i)\\bauthorization[\"']?[ \\t]*[:=][ \\t]*[\"']?(?:bearer|basic)[ \\t]+[\"']?[^\\s\"'<`]")
	// savedAssign is a value given to a variable named like a secret. PWD and
	// PASS alone are not: a folder, and a count of tests.
	savedAssign = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_])` +
		`(?:[A-Za-z0-9_]+_(?:TOKEN|PASS|PASSWORD|PASSWD|PWD|SECRET|(?:API|ACCESS|SECRET|PRIVATE|SIGNING|ENCRYPTION)_?KEY)|TOKEN|SECRET)` +
		"(?:=|[ \\t]+=[ \\t]*)[\"']?[^\\s\"'=<;&|)`]")
	savedPrefix = regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])(?:(?:hf|npm)_[A-Za-z0-9]{30,}|glsa_[A-Za-z0-9_]{20,})`)

	// A plain word after a colon or "Bearer" is prose: "the password: ask the lead".
	savedBearerWord = regexp.MustCompile(`(?i)(\b(?:bearer|basic)[ \t]+)[A-Za-z'’-]{1,20}[.,;:!?)]*(\s|$)`)
	savedColonWord  = regexp.MustCompile(`:[ \t]*([A-Za-z'’-]{1,20}[.,;:!?)]*(?:\s|$))`)
)

// dropVars puts an empty value where only a variable or a command stands.
func dropVars(t string) string {
	t = savedVarValue.ReplaceAllString(t, `${1}""${2}`)
	t = savedCmdValue.ReplaceAllString(t, `${1}"" ${2}`)
	return savedURLVar.ReplaceAllString(t, "://")
}

func textLooksSecret(t string) bool {
	t = dropVars(t)
	_, found := secretshape.Find([]byte(t))
	return found || mask.Display(t) != t || bundle.HasURLCredentials([]byte(t)) ||
		savedAuthHeader.MatchString(t) || savedAssign.MatchString(t) || savedPrefix.MatchString(t)
}

// nameLooksSecret is textLooksSecret for a name, which it refuses: plain words
// must pass.
func nameLooksSecret(t string) bool {
	t = savedBearerWord.ReplaceAllString(t, `${1}""${2}`)
	return savedAuthHeader.MatchString(dropVars(t)) || textLooksSecret(savedColonWord.ReplaceAllString(t, " $1"))
}
