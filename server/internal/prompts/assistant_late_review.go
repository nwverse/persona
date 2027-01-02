package prompts

// LateSupervisor is who has not reviewed a finished task in time. ID is empty when the reader may not know (a private space).
type LateSupervisor struct{ ID string }
