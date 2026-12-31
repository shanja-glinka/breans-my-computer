package devicetrust

import (
	"errors"
	"slices"
	"time"

	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/domain/devicegrant"
)

// decide lets an approved device answer for the person about a device that waits (D-279). The signature names the key and the answer, so the
// server can neither turn a refusal into an approval nor put another key in its place. The first attempt spends the challenge, whatever comes
// of it.
func (b *Book) decide(in ws1.DevicesRequest) (decided *ws1.WaitingDevice, by, refusal string) {
	if !b.consume(in.Challenge, in.DeviceID, ws1.DevicesDecisionChallenge) {
		return nil, "", ws1.DevicesRefusedChallenge
	}
	decision := devicegrant.Decision{HostID: b.cfg.HostID, DeviceID: in.RequestedID, Allow: in.Allow, Challenge: in.Challenge}
	if _, err := decision.Bytes(); err != nil {
		return nil, "", ws1.DevicesRefusedInvalid
	}
	err := b.change(func(s *state, now time.Time) error {
		i := slices.IndexFunc(s.Devices, func(d Device) bool { return d.ID == in.DeviceID })
		if i < 0 {
			refusal = ws1.DevicesRefusedDevice
			return ErrNotFound
		}
		by = s.Devices[i].Name
		key, err := devicegrant.ParseKey(s.Devices[i].PublicKey)
		if err != nil || !key.Verify(decision, in.Signature) {
			refusal = ws1.DevicesRefusedSignature
			return ErrNotFound
		}
		if i := waits(s, in.RequestedID); i >= 0 {
			shown := waiting(s.Pending[i], now)
			decided = &shown
		}
		return answer(s, in.RequestedID, in.DeviceID, in.Allow, now)
	})
	switch {
	case refusal != "":
		return nil, "", refusal
	case errors.Is(err, ErrNotFound):
		return nil, "", ws1.DevicesRefusedRequest
	case errors.Is(err, errFull):
		return nil, "", ws1.DevicesRefusedFull
	case err != nil:
		return nil, "", ws1.DevicesRefusedStore
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.asking == in.RequestedID && b.closeWindow != nil {
		b.closeWindow() // the same question may still stand on the screen of the computer
	}
	b.remember(in.RequestedID, in.Allow)
	return decided, by, ""
}

// waits returns the place of the request of the device id, or -1.
func waits(s *state, id string) int {
	return slices.IndexFunc(s.Pending, func(r Request) bool { return r.ID == id })
}

// answer ends the request of the device id by the word of the person. The first answer counts, wherever it was given: a request that waits no
// more is [ErrNotFound].
func answer(s *state, id, by string, allow bool, now time.Time) error {
	i := waits(s, id)
	if i < 0 {
		return ErrNotFound
	}
	if allow {
		_, err := approve(s, s.Pending[i], by, now)
		return err
	}
	s.Pending = slices.Delete(s.Pending, i, i+1)
	return nil
}

// remember keeps a refusal for a while, and an approval gives the hourly bounds back. The caller holds b.mu.
func (b *Book) remember(id string, allow bool) {
	if allow {
		b.dialogs, b.tells = nil, nil
		return
	}
	b.refused[id] = b.cfg.Now().Add(refusedFor)
}

// waiting is a request as the devices of the person see it.
func waiting(r Request, now time.Time) ws1.WaitingDevice {
	return ws1.WaitingDevice{ID: r.ID, RequestID: r.Ref, Name: r.Name, PublicKey: r.PublicKey, SecondsLeft: int64(r.Until.Sub(now) / time.Second), Tell: r.Tell}
}
