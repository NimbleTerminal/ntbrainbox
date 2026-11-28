module nimbleterminal.dev/ntbrainbox

go 1.26.0

require (
	nimbleterminal.dev/ntbrainbox/pkg/brainbox v0.0.0
	nimbleterminal.dev/ntconfine v0.2.0
)

require (
	github.com/google/jsonschema-go v0.4.3 // indirect
	nimbleterminal.dev/ntconfine/pkg/confine v0.3.0 // indirect
)

// The MIT module lives in this repository and is not tagged yet.
replace nimbleterminal.dev/ntbrainbox/pkg/brainbox => ./pkg/brainbox

// Policy.ProxySocket, GPU, AllowSignals and AllowMetadata are on ntconfine's
// agent-workloads branch, not in a release. Until they are, ntconfine must be
// checked out beside this repository on that branch. Remove both lines when a
// release has them.
replace nimbleterminal.dev/ntconfine => ../ntconfine

replace nimbleterminal.dev/ntconfine/pkg/confine => ../ntconfine/pkg/confine
