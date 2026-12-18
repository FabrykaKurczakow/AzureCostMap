package model

// GuestCapacity is guest-OS filesystem usage for one volume — the free-space signal
// platform metrics cannot see (do NOT treat disk SIZE as USED capacity).
// It is the capacity-right-sizing input the dormant GuestMetrics port returns; no
// adapter produces it yet (NoGuestMetrics yields none).
type GuestCapacity struct {
	DiskResourceID string
	Mount          string
	UsedBytes      int64
	SizeBytes      int64
}
