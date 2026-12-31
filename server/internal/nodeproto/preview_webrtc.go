package nodeproto

// PreviewWebRTCV1 is the additive, opt-in capability for the remote browser's WebRTC media path (RFC #51948
// Track B): a capable node accepts preview.rtc.signal frames (offer, answer, trickle ICE candidate and degrade)
// bound to a preview session and tab, and the hub routes signaling only to a node that announces it. Older nodes
// omit the capability and stay on the Phase 1 CDP stream without any error; an older hub ignores the unknown
// capability and never sends signaling. The capability is optional and never becomes part of Required.
//
// Nodes do not advertise PreviewWebRTCV1 yet: the node-side preview.rtc.signal handler and peer arrive in slice
// B2.2. Announcing it now would make a new hub route signaling RPCs to a node that has no handler (502), so the
// constant stays out of the global Announced list until that handler lands.
const PreviewWebRTCV1 = "preview_webrtc_v1"
