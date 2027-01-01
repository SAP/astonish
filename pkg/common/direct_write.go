package common

// DirectWriteMaxBytes is the largest write_file content accepted in one call.
// Larger content must be written in sections (a continuation marker plus
// edit_file); the agent refuses bigger direct writes before they run.
const DirectWriteMaxBytes = 48 * 1024
