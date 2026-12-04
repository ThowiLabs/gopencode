package version

// Version is the gopencode version shown by --version.
// Default "dev": release builds inject the git tag via ldflags.
var Version = "dev"

// OpencodeCompat is the opencode design / behaviour this stage clones.
const OpencodeCompat = "opencode 2.4.3 (design only, stage 1 skeleton)"
