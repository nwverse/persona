package codehandoff

import (
	"context"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/devicewire"
	wire "github.com/nwverse/persona/server/internal/repositorywire"
)

// advance applies change to a handoff, writes it, and takes its steps until it rests or a computer does not answer.
// Each step is safe to repeat and its result is written before the next, so a restart goes on where this stopped.
func (s *Service) advance(ctx context.Context, id string, change func(*handoff) error) (devicewire.CodeHandoffView, error) {
	var none devicewire.CodeHandoffView
	release, err := s.hold(ctx, id)
	if err != nil {
		return none, err
	}
	defer release()
	h, err := s.load(ctx, id)
	if err != nil {
		return none, err
	}
	if change != nil {
		was := h.phase()
		if err := change(h); err != nil {
			return s.view(h), err
		}
		if h.phase() != was {
			h.Error = ""
		}
		if err := s.save(ctx, h); err != nil {
			return none, err
		}
	}
	steps := map[devicewire.CodeHandoffPhase]func(context.Context, *handoff) error{
		devicewire.CodeHandoffPreparing: s.deliver, devicewire.CodeHandoffReturning: s.bringBack,
		devicewire.CodeHandoffClosing: s.closeCopy, devicewire.CodeHandoffDeleting: s.deleteCopies,
	}
	var failed error
	for step := steps[h.phase()]; step != nil; step = steps[h.phase()] {
		was := h.phase()
		err := step(ctx, h)
		if err != nil {
			h.Error = err.Error()
			failed = errors.Join(failed, err)
		} else if failed == nil {
			h.Error = ""
		}
		if saveErr := s.save(ctx, h); saveErr != nil {
			return none, errors.Join(failed, saveErr)
		}
		if h.phase() == was { // the same step again needs the computer to be back
			break
		}
	}
	return s.view(h), failed
}

// deliver packs on the source, carries the package and opens it on the target.
func (s *Service) deliver(ctx context.Context, h *handoff) error {
	err := s.tryDeliver(ctx, h)
	if refused(err) != "" { // it will not work later either: what arrived is closed, in case it was opened, and goes
		h.Failed = true
		h.set(devicewire.CodeHandoffClosing)
	}
	return err
}

func (s *Service) tryDeliver(ctx context.Context, h *handoff) error {
	var pkg wire.CodeHandoffPackage
	if err := s.call(ctx, h.source(), longStep, wire.MethodCodeHandoffPack, wire.CodeHandoffPackRequest{Grant: h.Grant,
		Repository: h.Root, Commit: h.Commit, Dirs: h.Dirs, Exclude: h.Exclude, Within: h.Within}, &pkg); err != nil {
		return err
	}
	if pkg.ManifestDigest != h.Sent.ManifestDigest || pkg.Commit != h.Commit {
		return refuse(wire.CodeHandoffMismatch, "the files are not the ones that were checked and confirmed")
	}
	h.Sent = pkg
	if err := s.carry(ctx, h, h.source(), h.target(), pkg); err != nil {
		return err
	}
	var opened wire.CodeHandoffOpened
	if err := s.call(ctx, h.target(), longStep, wire.MethodCodeHandoffOpen, wire.CodeHandoffOpenRequest{Grant: h.Grant, SHA256: pkg.SHA256,
		ManifestDigest: pkg.ManifestDigest}, &opened); err != nil {
		return err
	}
	h.Path = opened.Path
	h.set(devicewire.CodeHandoffSent)
	return nil
}

// carry takes a package from one node to the other, a piece at a time and never onto this computer's disk. It asks the
// receiver first how much it has, so a transfer that was cut off goes on from there.
func (s *Service) carry(ctx context.Context, h *handoff, from, to string, pkg wire.CodeHandoffPackage) error {
	put := wire.CodeHandoffReceiveRequest{Grant: h.Grant, Size: pkg.Size, SHA256: pkg.SHA256}
	var got wire.CodeHandoffReceived
	if err := s.call(ctx, to, quickStep, wire.MethodCodeHandoffReceive, put, &got); err != nil {
		return err
	}
	for got.Have < pkg.Size {
		var piece wire.CodeHandoffChunk
		if err := s.call(ctx, from, quickStep, wire.MethodCodeHandoffRead, wire.CodeHandoffReadRequest{ID: h.Grant.ID, SHA256: pkg.SHA256, Offset: got.Have}, &piece); err != nil {
			return err
		}
		if len(piece.Data) == 0 {
			return refuse(wire.CodeHandoffMismatch, "the package ended early")
		}
		put.Offset, put.Data = got.Have, piece.Data
		was := got.Have
		if err := s.call(ctx, to, quickStep, wire.MethodCodeHandoffReceive, put, &got); err != nil {
			return err
		}
		if got.Have <= was {
			return refuse(wire.CodeHandoffMismatch, "the receiving computer did not take the package")
		}
	}
	return nil
}

// bringBack collects the changes and has the source store them. Only its answer that they are stored and read back
// allows the deletion, and that answer is written down before anything is deleted.
func (s *Service) bringBack(ctx context.Context, h *handoff) error {
	var back wire.CodeHandoffPackage
	if err := s.call(ctx, h.target(), longStep, wire.MethodCodeHandoffCollect, wire.CodeHandoffCollectRequest{ID: h.Grant.ID,
		DropIgnored: h.DropIgnored, Rescue: h.Reason != ""}, &back); err != nil {
		switch code := refused(err); {
		case code == wire.CodeHandoffExpired && h.Reason == "":
			h.Reason = devicewire.CodeHandoffExpired
			h.set(devicewire.CodeHandoffClosing)
		case code != "":
			h.set(h.rests())
		}
		return err
	}
	result := &devicewire.CodeHandoffResult{Changed: back.Changed, At: s.now().UTC()}
	if h.Grant.Access == wire.CodeHandoffEdit {
		if err := s.storeChanges(ctx, h, back, result); err != nil {
			if refused(err) != "" {
				if reopenErr := s.call(ctx, h.target(), longStep, wire.MethodCodeHandoffReopen, wire.CodeHandoffRef{ID: h.Grant.ID}, nil); reopenErr != nil {
					return errors.Join(err, reopenErr) // still returning: the next try collects the same package and reopens then
				}
				h.set(h.rests())
			}
			return err
		}
	} else if back.Changed != 0 {
		h.set(h.rests())
		return refuse(wire.CodeHandoffDenied, "a read-only handoff came back with changes")
	}
	h.Returned, h.Proof, h.ContentDigest, h.Unreturned = result, wire.CodeHandoffPurgeReturned, back.ContentDigest, 0
	h.set(devicewire.CodeHandoffDeleting)
	return nil
}

// rests is where a handoff goes back to when its changes were not taken.
func (h *handoff) rests() devicewire.CodeHandoffPhase {
	if h.Reason != "" {
		return devicewire.CodeHandoffClosed
	}
	return devicewire.CodeHandoffSent
}

func (s *Service) storeChanges(ctx context.Context, h *handoff, back wire.CodeHandoffPackage, result *devicewire.CodeHandoffResult) error {
	if err := s.carry(ctx, h, h.target(), h.source(), back); err != nil {
		return err
	}
	var applied wire.CodeHandoffApplied
	if err := s.call(ctx, h.source(), longStep, wire.MethodCodeHandoffApply, wire.CodeHandoffApplyRequest{Grant: h.Grant, SHA256: back.SHA256,
		ManifestDigest: h.Sent.ManifestDigest}, &applied); err != nil {
		return err
	}
	if applied.Changed != back.Changed || applied.Commit == "" || back.Changed > 0 && applied.Branch != h.Grant.ID.Branch() {
		return refuse(wire.CodeHandoffMismatch, "the source did not confirm every change, so nothing is deleted")
	}
	result.Branch, result.Commit, result.BaseMoved = applied.Branch, applied.Commit, applied.BaseMoved
	return nil
}

// closeCopy ends the access on the target. A copy without changes goes on to its deletion; one with changes stays,
// closed, until someone decides.
func (s *Service) closeCopy(ctx context.Context, h *handoff) error {
	reason := wire.CodeHandoffClosed
	if h.Reason == devicewire.CodeHandoffExpired {
		reason = wire.CodeHandoffExpired
	}
	var state wire.CodeHandoffState
	err := s.call(ctx, h.target(), longStep, wire.MethodCodeHandoffSeal, wire.CodeHandoffSealRequest{ID: h.Grant.ID, Reason: reason}, &state)
	if err != nil && refused(err) != wire.CodeHandoffUnknown { // unknown: nothing had arrived there
		return err
	}
	var running error
	if state.Running > 0 {
		running = fmt.Errorf("%s: %d sessions in the copy have not stopped yet", s.computer(h.target()).Name, state.Running)
	}
	if h.Unreturned = state.Unreturned; h.Unreturned != 0 { // someone can decide about them whether or not all has stopped
		if h.Failed = false; h.Reason == "" && h.Returned == nil {
			h.Reason = devicewire.CodeHandoffRevoked
		}
		h.set(devicewire.CodeHandoffClosed)
		return running
	}
	if running != nil {
		return running
	}
	h.Proof = wire.CodeHandoffPurgeUnchanged
	h.set(devicewire.CodeHandoffDeleting)
	return nil
}

// deleteCopies has both computers delete what they hold. The handoff counts as deleted only when both said so.
func (s *Service) deleteCopies(ctx context.Context, h *handoff) error {
	if h.Deleted == nil {
		var done wire.CodeHandoffPurged
		err := s.call(ctx, h.target(), longStep, wire.MethodCodeHandoffPurge, wire.CodeHandoffPurgeRequest{ID: h.Grant.ID, Proof: h.Proof, ContentDigest: h.ContentDigest}, &done)
		switch code := refused(err); {
		case code == wire.CodeHandoffUnreturned || code == wire.CodeHandoffMismatch && h.Proof == wire.CodeHandoffPurgeReturned:
			// Someone wrote to it after its changes were packed: it is closed and kept instead.
			h.set(devicewire.CodeHandoffClosing)
			return err
		case err != nil:
			return err
		case !done.Deleted:
			return errors.New(s.computer(h.target()).Name + " did not confirm the deletion")
		}
		h.Deleted = &devicewire.CodeHandoffDeletion{Files: done.Files, Bytes: done.Bytes, At: done.At}
		if err := s.save(ctx, h); err != nil {
			return err
		}
	}
	var done wire.CodeHandoffPurged
	if err := s.call(ctx, h.source(), longStep, wire.MethodCodeHandoffPurge, wire.CodeHandoffPurgeRequest{ID: h.Grant.ID, Proof: h.Proof}, &done); err != nil {
		return err
	}
	if !done.Deleted {
		return errors.New(s.computer(h.source()).Name + " did not confirm the deletion of its package")
	}
	h.Path = ""
	if h.set(devicewire.CodeHandoffDeleted); h.Failed {
		h.set(devicewire.CodeHandoffFailed)
	}
	return nil
}
