module nimbleterminal.dev/ntbrainbox

go 1.26.0

require (
	nimbleterminal.dev/ntbrainbox/pkg/brainbox v0.0.0
	nimbleterminal.dev/ntconfine v0.4.0
)

require (
	github.com/google/jsonschema-go v0.4.3 // indirect
	nimbleterminal.dev/ntconfine/pkg/confine v0.4.0 // indirect
)

// The MIT module lives in this repository and is not tagged yet.
replace nimbleterminal.dev/ntbrainbox/pkg/brainbox => ./pkg/brainbox
