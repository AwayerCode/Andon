package reedharness

import "embed"

// SkillsFS embeds the 5 top-level reed-* phase skill files.
//
//go:embed skills/reed-*/SKILL.md
var SkillsFS embed.FS

// ExamplesFS embeds target-project onboarding templates under examples/.
//
//go:embed examples/*
var ExamplesFS embed.FS
