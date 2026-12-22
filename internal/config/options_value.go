package config

// ValidOptionValue reports whether v is a value def accepts. It is the one
// check every enum site uses (config load, Validate, ValidateProfile, the
// option helpers and the launcher), so a value that one site saves is never
// dropped by another. A bool option takes a bool. An enum takes a string that
// is one of its Choices, or, when AllowCustom is set, any string with the shape
// of a model id (ValidModelID). The shape check keeps a typed value from being
// read as a flag or a shell word; it does not say the agent knows the model.
func ValidOptionValue(def OptionDef, v any) bool {
	switch def.Type {
	case OptBool:
		_, ok := v.(bool)
		return ok
	case OptEnum:
		s, ok := v.(string)
		if !ok {
			return false
		}
		return def.hasChoice(s) || (def.AllowCustom && ValidModelID(s))
	}
	return false
}

// hasChoice reports whether s is one of the def's listed choices. It answers
// "what does this def list", not "is this value valid": a value check must use
// ValidOptionValue.
func (d OptionDef) hasChoice(s string) bool { return contains(d.Choices, s) }
