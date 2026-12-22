package agent

import "errors"

// ErrConnectionLost marks a run that failed because the provider's service
// could not be reached. It never covers authentication, quota or model errors.
var ErrConnectionLost = errors.New("connection to the provider was lost")
