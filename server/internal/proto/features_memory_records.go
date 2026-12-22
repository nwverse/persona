package proto

// FeatureMemoryRecords announces the owner-facing memory record projection.
const FeatureMemoryRecords = "memory_records"

func init() { Features = append(Features, FeatureMemoryRecords) }
