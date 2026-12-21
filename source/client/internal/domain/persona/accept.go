package persona

import "slices"

// MergeAcceptedTraits builds the traits of the behaviour version a newly
// accepted profile becomes, from the agent's current configuration
// (existing) and the traits that profile derives (derived, as
// [DerivedTraits] returns them; zero for a dialog-baseline profile, which
// derives nothing):
//
//   - the result pins the profile: [Traits.Profile] holds derived's value
//     for every catalogue axis, and an axis derived does not describe is
//     unknown — «нет данных», never a guess;
//   - an axis absent from existing (unset — «не настроено») stays absent:
//     accepting a profile never starts characterizing an axis the operator
//     never opted into;
//   - an axis the operator set to [StateInherit], or one already
//     [Value.Inherited] from an earlier profile, takes the new profile's
//     value (see [Traits.Profile]) — the one case a re-acceptance changes;
//   - every other existing axis (a manual level or unknown, or a derived
//     value the operator has since edited) is preserved exactly;
//   - the mode is the operator's (AP-I17, C-09 of IMPL-040): an explicit
//     [ModeHybrid] or [ModeStrict] is kept, so manual overrides stay
//     allowed in hybrid across any number of acceptances. Only the default
//     [ModeDesigned] — a character that claims to describe no real person,
//     which stops being true once a profile is pinned — changes: to
//     [ModeStrict], the mode of an accepted profile with no overrides, or
//     to [ModeHybrid] when the operator's own levels remain (owner report
//     of 5 Oct 2026: strict turned every manual axis into a conflict, so a
//     profile of an agent with any configured character never applied).
//
// It never mutates existing or derived. Conflicts of the result (for
// example a manual override under an explicit strict mode) are reported
// by [Conflicts], never resolved here.
func MergeAcceptedTraits(existing, derived Traits) Traits {
	explicit := existing.Mode == ModeHybrid || existing.Mode == ModeStrict
	out := Traits{CatalogVersion: CatalogVersion, Mode: existing.Mode, Axes: map[AxisID]Value{}, Profile: map[AxisID]Value{}, StrongLanguage: existing.StrongLanguage, compilerRevision: existing.compilerRevision}
	for _, a := range NewCatalog().Axes {
		// A profile never carries the additional axes (D-169 п. 3); the owner's own values of them stay in Axes.
		if a.Group != GroupExtra {
			out.Profile[a.ID] = profileValue(derived.Axes[a.ID])
		}
		if current, ok := existing.Axes[a.ID]; ok {
			out.Axes[a.ID] = current
		}
	}
	out = resolveInherited(out)
	if !explicit {
		out.Mode = ModeStrict
		for _, v := range out.Axes {
			if statesLevels(v) && v.Origin != OriginDerived {
				out.Mode = ModeHybrid
				break
			}
		}
	}
	return out
}

// ApplyPinnedProfile returns edited — traits an operator just submitted in
// the editor — with the server-owned part of the current behaviour version
// carried over (AP-I17): current's pinned [Traits.Profile] replaces
// whatever edited carried, and every inheriting axis is resolved from it,
// so saving the form with an axis set to «наследовать» yields the pinned
// profile's value at once rather than only at the next acceptance. An axis
// edited echoes back with [OriginDerived] (the editor never authors that
// origin: a hand edit turns it into [OriginDerivedEdited]) whose current
// value is [Value.Inherited] keeps inheriting, so a round trip through the
// API document, which does not carry the flag, loses neither the link to
// the profile nor rules the editor cannot show. Without a pinned profile
// inherit axes stay as they are and compile like unset. The switch of
// strong language is the edited document's, except that input which did not
// carry it ([Traits.KeepStrongLanguage]) keeps the current behaviour's. It
// never mutates its arguments; validation stays with [Prepare].
func ApplyPinnedProfile(edited, current Traits) Traits {
	out := Traits{CatalogVersion: edited.CatalogVersion, Mode: edited.Mode, Axes: make(map[AxisID]Value, len(edited.Axes)), StrongLanguage: edited.StrongLanguage, compilerRevision: current.compilerRevision}
	if edited.KeepStrongLanguage {
		out.StrongLanguage = current.StrongLanguage
	}
	if len(current.Profile) > 0 {
		out.Profile = make(map[AxisID]Value, len(current.Profile))
		for id, v := range current.Profile {
			out.Profile[id] = cloneValue(v)
		}
	}
	for id, v := range edited.Axes {
		v = cloneValue(v)
		v.Inherited = v.Origin == OriginDerived && current.Axes[id].Inherited
		out.Axes[id] = v
	}
	return resolveInherited(out)
}

// resolveInherited returns t with every inheriting axis — [StateInherit]
// or [Value.Inherited] — replaced by the pinned profile's value for that
// axis, marked [Value.Inherited] with [OriginDerived]; an axis the profile
// does not describe resolves to unknown, except the additional axes (D-169 п. 3), which a profile never describes and which keep the
// state the operator sent for [Normalize] to refuse. Without a pinned profile t is
// returned unchanged. It is the single resolution rule behind
// [MergeAcceptedTraits], [ApplyPinnedProfile], [Conflicts] and [Compile],
// and is idempotent.
func resolveInherited(t Traits) Traits {
	if len(t.Profile) == 0 {
		return t
	}
	axes := make(map[AxisID]Value, len(t.Axes))
	for id, v := range t.Axes {
		if (v.State == StateInherit || v.Inherited) && !isExtraAxis(id) {
			v = profileValue(t.Profile[id])
			v.Inherited = true
		}
		axes[id] = v
	}
	t.Axes = axes
	return t
}

// isExtraAxis reports whether id belongs to the additional group: its axes are never described by a profile, so they never resolve from
// it and a state of inheriting stays what the operator sent for [Normalize] to refuse.
func isExtraAxis(id AxisID) bool {
	a, ok := NewCatalog().Axis(id)
	return ok && a.Group == GroupExtra
}

// profileValue is the pinned-profile form of one derived value: level or
// unknown with its rules and [OriginDerived]; anything else — an axis the
// profile does not describe — is unknown.
func profileValue(v Value) Value {
	switch v.State {
	case StateLevel, StateUnknown:
		return Value{State: v.State, Level: v.Level, Origin: OriginDerived, Rules: slices.Clone(v.Rules)}
	default:
		return Value{State: StateUnknown, Origin: OriginDerived}
	}
}

func cloneValue(v Value) Value {
	v.Rules = slices.Clone(v.Rules)
	return v
}

// WithoutProfile returns t as it compiles for a behaviour version that pins
// no imitation profile: [Traits.Profile] is dropped and every value
// resolved from it ([Value.Inherited]) goes back to [StateInherit], which
// compiles like unset. So does any other value of [OriginDerived]: a
// version accepted before IMPL-040 stored profile-derived values without
// the Inherited flag and without a Profile, and they are derived from a
// profile all the same. Operator values, [OriginDerivedEdited] included,
// are kept. A version without a profile link — or one whose package the
// thread may not receive — therefore never carries anything derived from a
// profile into the instructions (AP-I11 of IMPL-040, owner decision 4),
// whatever its stored traits hold.
func (t Traits) WithoutProfile() Traits {
	axes := make(map[AxisID]Value, len(t.Axes))
	for id, v := range t.Axes {
		if v.Inherited || v.Origin == OriginDerived {
			v = Value{State: StateInherit}
		}
		axes[id] = v
	}
	t.Axes, t.Profile = axes, nil
	return t
}
