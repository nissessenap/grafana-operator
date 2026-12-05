package fetchers

import "time"

// remoteFetchTimeout bounds a complete remote content fetch, from the first request to the last
// byte of the body. For OCI this spans the manifest and all layer reads; for grafana.com the
// revision lookup and the download share it. It is a variable only so tests can shorten it.
var remoteFetchTimeout = 30 * time.Second
