// Package meetingcodec holds files embedded into the binary.
package meetingcodec

import _ "embed"

// Skill is skills/meeting-codec/SKILL.md, installed into agents by `mcodec setup`.
//
//go:embed skills/meeting-codec/SKILL.md
var Skill []byte
