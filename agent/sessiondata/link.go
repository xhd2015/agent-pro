package sessiondata

// Link is where a session can be opened in the runner's own application: the
// page a person opens to read the conversation there.
//
// URL is empty when this runner has no application of its own to open the
// session in. A caller then has nothing to open, and says so rather than
// inventing an address for another surface.
type Link struct {
	URL string `json:"url,omitempty"`
}

// LinkOptions are what the caller knows about the reader's way in and the
// runner cannot: which origin the reader is on, and whether that origin is a
// public one the runner's credential must stay off.
type LinkOptions struct {
	// Base is the origin the reader reaches the runner's page on. Empty asks for
	// a path on the page the reader is already on: an embedded backend has no
	// origin of its own, and a relative link is how a browser reaches it.
	Base string
	// UseOwnOrigin asks the runner for its own address when Base is empty: the
	// caller could not say where the reader is (nothing resolved, a stale pin),
	// and the runner's configured endpoint is the best answer left. A runner
	// that has no origin of its own answers a path instead.
	UseOwnOrigin bool
	// OmitCredential reports that Base is a public mapping -- a tunnel host, a
	// phone -- where the link is seen and shared, so the runner's access token
	// must not ride it.
	OmitCredential bool
}
