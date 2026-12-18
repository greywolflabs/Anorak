// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

// PersonContainer is a person's own agent host container on a multi-user server
type PersonContainer struct {
	UserID int64 `json:"user_id"`
	// the person's username, empty once they are deleted
	Username string `json:"username"`
	// the person's uid/gid slot, -1 for a container or volume no record holds
	Slot int `json:"slot"`
	// active (it should run), removing (a removal under way), kept (its volume kept, holding the slot), or orphan (left in Podman without a record)
	State string `json:"state"`
	// the person's agent host, active or retiring, 0 for none
	HostID int64 `json:"host_id"`
	// the agent host image it runs, by ID
	Image string `json:"image"`
	// whether that is the image the install recorded last; after an upgrade the server makes each container again on it
	ImageCurrent bool `json:"image_current"`
	// the unit's ActiveState as systemd reports it, empty when it has no unit
	Unit string `json:"unit"`
	// whether the person's volume is there
	Volume bool `json:"volume"`
	// the disk the volume uses, in bytes, null when it can't be measured; the image and the copy of its layers each slot gets aren't in it
	VolumeBytes *int64 `json:"volume_bytes"`
	// a volume without a record whose slot another person holds, which only removing it sorts out
	Conflict bool `json:"conflict"`
}
