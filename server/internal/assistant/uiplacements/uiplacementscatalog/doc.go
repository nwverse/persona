// Package uiplacementscatalog is the single source of truth for Persona's optional UI placement catalog,
// declaring released behavior, recommended values, count rules, presets, and cross-client released constant
// generation from one domain-organized Go model.
//
// Governance note on catalog.gen.json vs. runtime outputs:
// Before governance rule updates are approved, scripts/ci/ui_governance/parity.py and policy.py still
// compare catalog.gen.json's released.visibility against legacy client declarations that report "hidden"
// for controls that already shipped visible before adoption (Web fixed/pre-adoption controls and native
// pre-adoption actions on Android, iOS, and HarmonyOS). To avoid relaxing any gate before rule approval,
// catalog.gen.json keeps those entries' released.visibility as "hidden" with a "pre_adoption" or "fixed"
// marker under mounts, while ReleasedForHost and all four generated client constant slices project the
// true unmounted released visibility directly and never emit "pre_adoption" or "fixed" as mount names.
//
//persona:layer library
package uiplacementscatalog
