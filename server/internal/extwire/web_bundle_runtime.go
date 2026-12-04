package extwire

const webBundleRuntimePath = "/api/v1/extensions/{id}/web-bundles/{page}"

type WebBundlePlace struct {
	Tier  WebBundleTier `json:"tier"`
	Entry string        `json:"entry"`
}

type WebBundleResources struct {
	Scripts map[string]string `json:"scripts,omitempty"`
	Styles  map[string]string `json:"styles,omitempty"`
}

type WebBundlePayload struct {
	Digest    PageDigest         `json:"digest"`
	Revision  PageRevision       `json:"revision"`
	Entry     string             `json:"entry"`
	HTML      string             `json:"html"`
	Assets    map[string]string  `json:"assets"`
	Resources WebBundleResources `json:"resources,omitzero"`
}

// WebBundleInstance pins a page and any action confirmation to the grant it opened with.
type WebBundleInstance struct {
	WebBundleIntent
	ActivationID          WebBundleActivationID `json:"activation_id"`
	GrantID               WebBundleGrantID      `json:"grant_id"`
	BackendArtifactDigest PageDigest            `json:"backend_artifact_digest,omitempty"`
}

const WebBundleActionBytesMost = 16 << 10

type WebBundleActionRequest struct {
	WebBundleInstance
	UserGesture bool              `json:"user_gesture"`
	Confirmed   bool              `json:"confirmed,omitempty"`
	Payload     map[string]string `json:"payload,omitempty"`
}

// WebBundleActionResponse projects data from the existing ui.action result.
// It carries text for the guest and never opens URLs or pages in Persona.
type WebBundleActionResponse struct {
	Toast string `json:"toast,omitempty"`
	State string `json:"state,omitempty"`
}

type WebBundleRevokedEvent struct {
	Type    string           `json:"type"`
	Manager string           `json:"manager"`
	GrantID WebBundleGrantID `json:"grant_id"`
}
