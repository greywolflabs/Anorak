// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/services/anorak/runners"
	"gitea.dev/services/audit"

	"xorm.io/builder"
)

var (
	errPeopleOff      = agentErr(http.StatusConflict, "not_multi", "people get their own containers only on a multi-user install with Podman")
	errHostActive     = agentErr(http.StatusConflict, "host_active", "the person's agent host is still active or retiring: remove it (Site Administration > Agents) and let its retirement finish, or forget it, first")
	errLoopbackURL    = agentErr(http.StatusConflict, "loopback_root_url", "ROOT_URL points at this machine's loopback, which people's containers can't reach: set it to an address or name they can")
	errVolumeConflict = agentErr(http.StatusConflict, "volume_conflict", "the person's volume belongs to another uid/gid slot: remove it with DELETE /api/v1/admin/agents/containers/{user_id}?volume=true first")
	errUpgrading      = agentErr(http.StatusConflict, "upgrading", "Anorak is being upgraded: people's agent hosts start again when that's done")
)

func errNoSlot(n int) *AgentError {
	return agentErr(http.StatusConflict, "no_slot", "all %d people's slots are taken: run the install again with a larger --max-people, or remove a kept volume", n)
}

// PersonContainerInfo is a person's container as the admin sees it.
type PersonContainerInfo struct {
	UserID   int64
	Person   *user_model.User // nil once deleted
	Row      *anorak_model.PersonContainer
	HostID   int64 // the person's host, active or retiring, 0 for none
	Host     *anorak_model.AgentRunner
	Unit     string // the unit's ActiveState, "" when it has none
	UnitInfo runners.PersonUnit
	UnitErr  error // the unit can't be read
	Volume   bool
	Conflict bool // a volume without a row that can't have its slot
	// VolumeBytes is the disk the volume uses, nil when there is none or it can't be measured
	VolumeBytes *int64
	// ImageCurrent is a container on the image the install recorded last, which an upgrade's container isn't until it
	// is made again
	ImageCurrent bool
}

// peopleConfig is the install's word on people's containers, refused as not multi when it says nothing
func peopleConfig() (*runners.PeopleConfig, error) {
	c, err := runners.People()
	if errors.Is(err, runners.ErrPeopleOff) || errors.Is(err, runners.ErrUnsupported) {
		return nil, errPeopleOff
	}
	return c, err
}

// peopleWork is a request's context for making or removing a container, which outlasts a browser that gives up
// waiting while another person's first start holds Podman, but not the server or two such waits
func peopleWork(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(runners.MayWait(context.WithoutCancel(ctx), runners.PeopleWait), 2*runners.PeopleWait)
	stop := context.AfterFunc(graceful.GetManager().ShutdownContext(), cancel)
	return ctx, func() { stop(); cancel() }
}

// withPerson runs fn under the person's lock, the one making, rotating and retiring their host and deleting them take,
// so no decision about their container races any of those.
func withPerson(ctx context.Context, userID int64, fn func(ctx context.Context) error) error {
	return globallock.LockAndDo(ctx, anorak_model.HostScopeLockKey(PersonHostScope(userID)), fn)
}

// EnsurePersonContainer makes sure the person's own agent host runs in its container on a multi-user server
//: their host, a uid/gid slot, a volume, the host's credentials
// as a Podman secret, and a Quadlet unit, each made when missing and checked otherwise. A secret written before a crash
// never counts: only one the row records with the host's current token hash does, and anything else gets a new token.
func EnsurePersonContainer(ctx context.Context, doer *user_model.User, userID int64) (*anorak_model.PersonContainer, error) {
	ctx, cancel := peopleWork(ctx)
	defer cancel()
	c, err := peopleConfig()
	if err != nil {
		return nil, err
	}
	if loopback, err := runners.LoopbackRoot(); err != nil {
		return nil, err
	} else if loopback {
		return nil, errLoopbackURL
	}
	var row *anorak_model.PersonContainer
	var made bool
	err = withPerson(ctx, userID, func(ctx context.Context) error {
		if draining, err := anorak_model.PeopleDraining(ctx); err != nil || draining { // the upgrade stops them next
			return cmp.Or(err, error(errUpgrading))
		}
		if err := checkSlotLocked(ctx, c, userID); err != nil { // before a host is made for one who gets no container
			return err
		}
		host, token, err := ensurePersonHostLocked(ctx, userID)
		if err != nil {
			return err
		}
		if row, err = personRowLocked(ctx, c, userID, nil); err != nil {
			return err
		}
		made, err = provisionLocked(ctx, c, row, host, token)
		return err
	})
	if err != nil {
		return nil, err
	}
	if made {
		audit.Record(ctx, audit_model.SystemAnorakPersonContainerStart, doer, "person_id", userID, "slot", row.Slot, "agent_host_id", row.HostID)
	}
	KickPeople()
	return row, nil
}

// personRowLocked returns the person's row ready to run: a removal under way is finished first, a kept one comes back
// with its slot, and a new one gets the lowest slot nobody holds, a volume left without a row included.
func personRowLocked(ctx context.Context, c *runners.PeopleConfig, userID int64, objs *runners.PersonObjects) (*anorak_model.PersonContainer, error) {
	row, err := anorak_model.GetPersonContainer(ctx, userID)
	if err != nil {
		return nil, err
	}
	if row != nil && row.State == anorak_model.PersonContainerRemoving {
		if err := finishRemovalLocked(ctx, row); err != nil {
			return nil, err
		}
		if row, err = anorak_model.GetPersonContainer(ctx, userID); err != nil {
			return nil, err
		}
	}
	if row != nil {
		if row.State != anorak_model.PersonContainerActive {
			row.State = anorak_model.PersonContainerActive
			if _, err := db.GetEngine(ctx).ID(row.ID).Cols("state").Update(row); err != nil {
				return nil, err
			}
		}
		return row, nil
	}
	if objs == nil {
		if objs, err = runners.ListPersonObjects(ctx); err != nil {
			return nil, err
		}
	}
	err = globallock.LockAndDo(ctx, anorak_model.PersonSlotsLockKey, func(ctx context.Context) error {
		slot, err := freeSlot(ctx, c, userID, objs)
		if err != nil {
			return err
		}
		row = &anorak_model.PersonContainer{UserID: userID, Slot: slot, State: anorak_model.PersonContainerActive}
		return db.Insert(ctx, row)
	})
	return row, err
}

// freeSlot is the slot a person without a row gets: their own volume's, left without a row, or else the lowest nobody
// holds, a volume left without a row counting as held. Call it under the slots lock to take it.
func freeSlot(ctx context.Context, c *runners.PeopleConfig, userID int64, objs *runners.PersonObjects) (int, error) {
	rows, err := anorak_model.PersonContainers(ctx)
	if err != nil {
		return 0, err
	}
	held := map[int]bool{}
	for _, r := range rows {
		held[r.Slot] = true
	}
	if _, ok := objs.Volumes[userID]; ok {
		if n, ok := volumeSlot(c, objs, userID, held); ok {
			return n, nil
		}
		return 0, errVolumeConflict
	}
	for _, label := range objs.Volumes {
		if n, err := strconv.Atoi(label); err == nil {
			held[n] = true
		}
	}
	for k := range c.MaxPeople {
		if !held[k] {
			return k, nil
		}
	}
	return 0, errNoSlot(c.MaxPeople)
}

// volumeSlot is the slot of a person's volume that no row records, when it may have it: in the account's map (below
// max_people) and held by no row or other volume.
func volumeSlot(c *runners.PeopleConfig, objs *runners.PersonObjects, userID int64, held map[int]bool) (int, bool) {
	n, err := strconv.Atoi(objs.Volumes[userID])
	if err != nil || n < 0 || n >= c.MaxPeople || held[n] {
		return 0, false
	}
	for id, label := range objs.Volumes {
		if m, err := strconv.Atoi(label); err == nil && m == n && id != userID {
			return 0, false
		}
	}
	return n, true
}

// checkSlotLocked refuses a person without a row who would get no slot, under their lock.
func checkSlotLocked(ctx context.Context, c *runners.PeopleConfig, userID int64) error {
	if row, err := anorak_model.GetPersonContainer(ctx, userID); err != nil || row != nil {
		return err
	}
	objs, err := runners.ListPersonObjects(ctx)
	if err != nil {
		return err
	}
	_, err = freeSlot(ctx, c, userID, objs)
	return err
}

// provisionLocked brings the person's container to what the row, host and config say, under the person's lock: it
// answers whether it made the container again, with new credentials, which a running one takes only through a new start.
// A container on another image than the config's (an upgrade) is made again too, with a new token. The row records the
// host, its token's hash and the image last, once the secret and unit hold them, so a run cut short anywhere is made
// again by the next one, and a row never names an image its unit doesn't.
// startPersonLocked starts the person's unit unless a drain began while it was being made: the drain runs in another
// process, so only its settle covers the moment between this check and the start.
func startPersonLocked(ctx context.Context, userID int64) error {
	if draining, err := anorak_model.PeopleDraining(ctx); err != nil || draining {
		return cmp.Or(err, error(errUpgrading))
	}
	return runners.StartPerson(ctx, userID)
}

func provisionLocked(ctx context.Context, c *runners.PeopleConfig, row *anorak_model.PersonContainer, host *anorak_model.AgentRunner, token string) (bool, error) {
	spec := runners.PersonSpec{UserID: row.UserID, Slot: row.Slot, Image: c.Image, Limits: c.Limits}
	secret, err := runners.PersonSecretExists(ctx, row.UserID)
	if err != nil {
		return false, err
	}
	unit, err := runners.PersonUnitWritten(row.UserID)
	if err != nil {
		return false, err
	}
	if token == "" && secret && unit && row.HostID == host.ID && row.TokenHash == host.TokenHash && row.Image == c.Image {
		if err := runners.WritePersonUnit(ctx, spec); err != nil { // limits an admin changed, taken at its next start
			return false, err
		}
		return false, startPersonLocked(ctx, row.UserID)
	}
	if err := runners.CheckPeople(ctx, c, c.Image); err != nil {
		return false, err
	}
	if err := runners.EnsurePersonVolume(ctx, row.UserID, row.Slot); errors.Is(err, runners.ErrVolumeConflict) {
		return false, errVolumeConflict
	} else if err != nil {
		return false, err
	}
	if unit || token == "" { // a running one would keep the old token and image
		if err := runners.StopPerson(ctx, row.UserID); err != nil {
			return false, err
		}
	}
	if token == "" { // the token behind any secret is lost or unproven, or the container is made again
		if token, err = rotatePersonHostTokenLocked(ctx, host); err != nil {
			return false, err
		}
	}
	data, err := json.Marshal(map[string]any{"url": setting.AppURL, "uuid": host.UUID, "token": token, "name": host.Name, "owner_id": row.UserID})
	if err != nil {
		return false, err
	}
	if err := runners.WritePersonSecret(ctx, row.UserID, data); err != nil {
		return false, err
	}
	if err := runners.WritePersonUnit(ctx, spec); err != nil {
		return false, err
	}
	if err := startPersonLocked(ctx, row.UserID); err != nil {
		return false, err
	}
	if row.Image != "" && row.Image != c.Image {
		log.Info("%s person %d's container made again on the agent host image %s", logPrefix, row.UserID, c.Image)
	}
	row.HostID, row.TokenHash, row.Image = host.ID, host.TokenHash, c.Image
	_, err = db.GetEngine(ctx).ID(row.ID).Cols("host_id", "token_hash", "image").Update(row)
	return true, err
}

// RemovePersonContainer removes the person's container and secret, and their volume when asked, which frees their
// slot. Refused while they have a host, active or retiring: a retiring one finishes inside its container.
func RemovePersonContainer(ctx context.Context, doer *user_model.User, userID int64, volume bool) error {
	ctx, cancel := peopleWork(ctx)
	defer cancel()
	if _, err := peopleConfig(); err != nil {
		return err
	}
	err := withPerson(ctx, userID, func(ctx context.Context) error {
		if host, err := personHostLocked(ctx, userID); err != nil {
			return err
		} else if host != nil {
			return errHostActive
		}
		row, err := anorak_model.GetPersonContainer(ctx, userID)
		if err != nil {
			return err
		}
		if row == nil { // what is left without a row, the volume only when asked
			return removeLeftoversLocked(ctx, userID, volume)
		}
		return startRemovalLocked(ctx, row, volume)
	})
	if err != nil {
		return err
	}
	audit.Record(ctx, audit_model.SystemAnorakPersonContainerRemove, doer, "person_id", userID, "volume", volume)
	KickPeople()
	return nil
}

// startRemovalLocked records what the removal is to do before anything stops, so a cut-short one is finished as asked.
func startRemovalLocked(ctx context.Context, row *anorak_model.PersonContainer, volume bool) error {
	row.State, row.RemoveVolume = anorak_model.PersonContainerRemoving, volume
	if _, err := db.GetEngine(ctx).ID(row.ID).Cols("state", "remove_volume").Update(row); err != nil {
		return err
	}
	return finishRemovalLocked(ctx, row)
}

// finishRemovalLocked takes a person's container apart in order, container, volume, secret, slot, each step done when
// there is nothing left to do. Kept volumes keep the slot.
func finishRemovalLocked(ctx context.Context, row *anorak_model.PersonContainer) error {
	if err := runners.RemovePersonUnit(ctx, row.UserID); err != nil {
		return err
	}
	if row.RemoveVolume {
		if err := runners.RemovePersonVolume(ctx, row.UserID); err != nil {
			return err
		}
	}
	if err := runners.RemovePersonSecret(ctx, row.UserID); err != nil {
		return err
	}
	if row.RemoveVolume {
		_, err := db.DeleteByID[anorak_model.PersonContainer](ctx, row.ID)
		log.Info("%s person %d's container, volume and slot %d removed", logPrefix, row.UserID, row.Slot)
		return err
	}
	row.State, row.HostID, row.TokenHash, row.RemoveVolume = anorak_model.PersonContainerKept, 0, "", false
	_, err := db.GetEngine(ctx).ID(row.ID).Cols("state", "host_id", "token_hash", "remove_volume").Update(row)
	log.Info("%s person %d's container removed, their volume kept in slot %d", logPrefix, row.UserID, row.Slot)
	return err
}

// removeLeftoversLocked removes a person's container pieces that no row records, the volume only when asked.
func removeLeftoversLocked(ctx context.Context, userID int64, volume bool) error {
	if err := runners.RemovePersonUnit(ctx, userID); err != nil {
		return err
	}
	if volume {
		if err := runners.RemovePersonVolume(ctx, userID); err != nil {
			return err
		}
	}
	return runners.RemovePersonSecret(ctx, userID)
}

// ListPersonContainers lists every person's container, row or leftover, for the admin.
func ListPersonContainers(ctx context.Context) ([]*PersonContainerInfo, error) {
	list, _, err := listPersonContainers(ctx)
	return list, err
}

// listPersonContainers is ListPersonContainers, with the slots rows and volumes hold, as a new person's slot counts them.
func listPersonContainers(ctx context.Context) ([]*PersonContainerInfo, map[int]bool, error) {
	c, err := peopleConfig()
	if err != nil {
		return nil, nil, err
	}
	rows, err := anorak_model.PersonContainers(ctx)
	if err != nil {
		return nil, nil, err
	}
	objs, err := runners.ListPersonObjects(ctx)
	if err != nil {
		return nil, nil, err
	}
	hosts, err := PersonAgentHosts(ctx)
	if err != nil {
		return nil, nil, err
	}
	hostOf := map[int64]*anorak_model.AgentRunner{}
	for _, h := range hosts {
		if hostOf[h.OwnerID] == nil {
			hostOf[h.OwnerID] = h
		}
	}
	held := map[int]bool{}
	byUser := map[int64]*anorak_model.PersonContainer{}
	for _, r := range rows {
		held[r.Slot], byUser[r.UserID] = true, r
	}
	sizes, err := runners.PersonVolumeSizes(ctx)
	if err != nil { // the list without sizes rather than none
		log.Warn("%s people's volumes can't be measured: %v", logPrefix, err)
	}
	ids := objs.People()
	for _, r := range rows {
		ids = append(ids, r.UserID)
	}
	var list []*PersonContainerInfo
	seen := map[int64]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		info := &PersonContainerInfo{UserID: id, Row: byUser[id], Host: hostOf[id]}
		if info.Host != nil {
			info.HostID = info.Host.ID
		}
		info.UnitInfo, info.UnitErr = runners.PersonUnitStatus(ctx, id)
		info.Unit = info.UnitInfo.Active
		_, info.Volume = objs.Volumes[id]
		if n, ok := sizes[id]; ok && info.Volume {
			info.VolumeBytes = &n
		}
		info.ImageCurrent = info.Row != nil && info.Row.Image == c.Image
		if info.Row == nil && info.Volume {
			_, ok := volumeSlot(c, objs, id, held)
			info.Conflict = !ok
		}
		if u, err := user_model.GetUserByID(ctx, id); err == nil {
			info.Person = u
		} else if !user_model.IsErrUserNotExist(err) {
			return nil, nil, err
		}
		list = append(list, info)
	}
	for _, label := range objs.Volumes { // a volume without a row holds its slot too
		if n, err := strconv.Atoi(label); err == nil {
			held[n] = true
		}
	}
	return list, held, nil
}

var peopleKick = make(chan struct{}, 1)

// KickPeople asks for a reconcile of people's containers soon.
func KickPeople() {
	select {
	case peopleKick <- struct{}{}:
	default:
	}
}

// PeopleEvery is how often people's containers are reconciled without a kick.
var PeopleEvery = 2 * time.Minute

// StartPeople reconciles people's containers in the background, at start once the account's user manager is up, then
// every PeopleEvery or when kicked; a server whose install isn't multi-user does nothing.
func StartPeople(ctx context.Context) {
	// a drain ends with the server that ran it: an upgrade stops it next, and one that didn't go ahead starts it again
	if err := anorak_model.SetPeopleDrain(ctx, 0); err != nil {
		log.Error("%s people's containers: %v", logPrefix, err)
	}
	go func() {
		if _, err := runners.People(); err == nil {
			if err := runners.WaitUserManager(ctx); err != nil {
				log.Warn("%s people's containers: %v, so their reconcile waits for the next pass", logPrefix, err)
			}
		}
		for {
			ReconcilePeople(ctx)
			select {
			case <-ctx.Done():
				return
			case <-peopleKick:
			case <-time.After(PeopleEvery):
			}
		}
	}()
}

// ReconcilePeople keeps people's containers in step with their hosts and people: every host, active or retiring, has
// a running container (a retiring one finishes its retirement inside); a container whose host's retirement finished or
// was forgotten goes, its volume and slot too once its person is deleted, kept while they exist; a removal cut short
// is finished; Podman's pieces no row records go, unless their person has a host, and a volume among them is kept,
// coming back as a kept row when its slot is free. Each person under their lock.
func ReconcilePeople(ctx context.Context) {
	ctx = runners.MayWait(ctx, runners.PeopleWait)
	c, err := runners.People()
	if errors.Is(err, runners.ErrPeopleOff) || errors.Is(err, runners.ErrUnsupported) {
		return
	} else if err != nil {
		log.Error("%s people's containers: %v", logPrefix, err)
		return
	}
	if draining, err := anorak_model.PeopleDraining(ctx); err != nil || draining { // the upgrade stops them next
		if err != nil {
			log.Error("%s people's containers: %v", logPrefix, err)
		}
		return
	}
	if loopback, _ := runners.LoopbackRoot(); loopback {
		log.Error("%s people's containers: %v", logPrefix, errLoopbackURL) // they keep running, unable to reach it
	}
	objs, err := runners.ListPersonObjects(ctx)
	if err != nil {
		log.Error("%s people's containers: %v", logPrefix, err)
		return
	}
	rows, err := anorak_model.PersonContainers(ctx)
	if err != nil {
		log.Error("%s people's containers: %v", logPrefix, err)
		return
	}
	hosts, err := PersonAgentHosts(ctx)
	if err != nil {
		log.Error("%s people's containers: %v", logPrefix, err)
		return
	}
	ids := objs.People()
	for _, r := range rows {
		ids = append(ids, r.UserID)
	}
	for _, h := range hosts {
		ids = append(ids, h.OwnerID)
	}
	seen := map[int64]bool{}
	for _, id := range ids {
		if seen[id] || ctx.Err() != nil {
			continue
		}
		seen[id] = true
		if err := withPerson(ctx, id, func(ctx context.Context) error { return reconcilePersonLocked(ctx, c, id, objs) }); err != nil {
			log.Error("%s person %d's container: %v", logPrefix, id, err)
		}
	}
	if err := prunePeopleImages(ctx, c); err != nil {
		log.Error("%s agent host images: %v", logPrefix, err)
	}
}

// prunePeopleImages removes the agent host images nothing starts again: not the config's, not one the install keeps
// for a restore, not one a unit file names. It waits while any container is still to be made on the config's image,
// and removes nothing when a list can't be read. Podman keeps an image a running container uses.
func prunePeopleImages(ctx context.Context, c *runners.PeopleConfig) error {
	return globallock.LockAndDo(ctx, anorak_model.PersonSlotsLockKey, func(ctx context.Context) error {
		rows, err := anorak_model.PersonContainers(ctx)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.State == anorak_model.PersonContainerActive && r.Image != c.Image {
				return nil
			}
		}
		keep, err := runners.PersonUnitImages()
		if err != nil {
			return err
		}
		keep[c.Image] = true
		for _, id := range c.Keep {
			keep[id] = true
		}
		images, err := runners.AgentHostImages(ctx)
		if err != nil {
			return err
		}
		for _, img := range images {
			if keep[img.ID] {
				continue
			}
			if err := runners.RemoveAgentHostImage(ctx, img.Name); err != nil {
				log.Warn("%s agent host image %s kept: %v", logPrefix, img.Name, err)
				continue
			}
			log.Info("%s agent host image %s (%s) removed: no container starts from it any more", logPrefix, img.Name, img.ID)
		}
		return nil
	})
}

func reconcilePersonLocked(ctx context.Context, c *runners.PeopleConfig, userID int64, objs *runners.PersonObjects) error {
	row, err := anorak_model.GetPersonContainer(ctx, userID)
	if err != nil {
		return err
	}
	host, err := personHostLocked(ctx, userID)
	if err != nil {
		return err
	}
	switch {
	case row != nil && row.State == anorak_model.PersonContainerRemoving:
		return finishRemovalLocked(ctx, row)
	case host != nil:
		if row == nil || row.State != anorak_model.PersonContainerActive {
			log.Info("%s person %d's host %d has no running container: making it", logPrefix, userID, host.ID)
		}
		if row, err = personRowLocked(ctx, c, userID, objs); err != nil {
			return err
		}
		_, err = provisionLocked(ctx, c, row, host, "")
		return err
	case row != nil && row.State == anorak_model.PersonContainerActive:
		gone, err := personGone(ctx, userID)
		if err != nil {
			return err
		}
		log.Info("%s person %d's host is gone: removing their container (volume too: %v)", logPrefix, userID, gone)
		return startRemovalLocked(ctx, row, gone)
	case row != nil: // kept: the slot goes with the volume, and both with the person
		if gone, err := personGone(ctx, userID); err != nil || gone {
			if gone {
				log.Info("%s person %d was deleted: removing their kept volume and slot %d", logPrefix, userID, row.Slot)
				err = startRemovalLocked(ctx, row, true)
			}
			return err
		}
		if _, ok := objs.Volumes[userID]; !ok {
			_, err := db.DeleteByID[anorak_model.PersonContainer](ctx, row.ID)
			log.Info("%s person %d's kept volume is gone: slot %d freed", logPrefix, userID, row.Slot)
			return err
		}
		return nil
	}
	if objs.Units[userID] || objs.Containers[userID] || objs.Secrets[userID] {
		log.Warn("%s person %d has a container but no record or host: removing it, keeping any volume", logPrefix, userID)
		if err := removeLeftoversLocked(ctx, userID, false); err != nil {
			return err
		}
	}
	label, ok := objs.Volumes[userID]
	if !ok {
		return nil
	}
	if gone, err := personGone(ctx, userID); err != nil || gone {
		if gone { // never adopted, which would remove it with the deleted person
			log.Warn("%s volume of deleted person %d found without a record: kept, remove it with the admin API when it isn't needed", logPrefix, userID)
		}
		return err
	}
	if _, err := strconv.Atoi(label); err != nil {
		log.Warn("%s volume of person %d has no slot label: kept, remove it with the admin API when it isn't needed", logPrefix, userID)
		return nil
	}
	return globallock.LockAndDo(ctx, anorak_model.PersonSlotsLockKey, func(ctx context.Context) error {
		rows, err := anorak_model.PersonContainers(ctx)
		if err != nil {
			return err
		}
		held := map[int]bool{}
		for _, r := range rows {
			held[r.Slot] = true
		}
		slot, ok := volumeSlot(c, objs, userID, held)
		if !ok {
			log.Warn("%s volume of person %d is labelled with slot %s, which another holds or the account's map doesn't cover: kept, listed as a conflict", logPrefix, userID, label)
			return nil
		}
		log.Info("%s volume of person %d found without a record: kept in slot %d", logPrefix, userID, slot)
		return db.Insert(ctx, &anorak_model.PersonContainer{UserID: userID, Slot: slot, State: anorak_model.PersonContainerKept})
	})
}

// PersonTurnsRunning counts the turns people's own hosts hold a lease for, active or running out, by person.
func PersonTurnsRunning(ctx context.Context) (map[int64]int, error) {
	var rows []struct {
		OwnerID int64
		N       int
	}
	err := db.GetEngine(ctx).Table("anorak_agent_lease").Join("INNER", "anorak_agent_runner", "anorak_agent_runner.id = anorak_agent_lease.runner_id").
		Where(builder.Eq{"anorak_agent_runner.level": anorak_model.HostLevelPerson}).
		And(builder.In("anorak_agent_lease.state", anorak_model.LeaseActive, anorak_model.LeaseExpiring)).
		Select("anorak_agent_runner.owner_id AS owner_id, COUNT(*) AS n").GroupBy("anorak_agent_runner.owner_id").Find(&rows)
	if err != nil {
		return nil, err
	}
	turns := map[int64]int{}
	for _, r := range rows {
		turns[r.OwnerID] = r.N
	}
	return turns, nil
}

// personHostDraining reports a person's own host that an upgrade holds new turns off.
func personHostDraining(ctx context.Context, host *anorak_model.AgentRunner) (bool, error) {
	if !IsPersonHost(host) {
		return false, nil
	}
	return anorak_model.PeopleDraining(ctx)
}

// personGone reports a deleted person.
func personGone(ctx context.Context, userID int64) (bool, error) {
	_, err := user_model.GetUserByID(ctx, userID)
	if user_model.IsErrUserNotExist(err) {
		return true, nil
	}
	return false, err
}

// IsPeopleOff reports a server where people's containers aren't on.
func IsPeopleOff(err error) bool {
	var ae *AgentError
	return errors.As(err, &ae) && ae.Code == "not_multi"
}
