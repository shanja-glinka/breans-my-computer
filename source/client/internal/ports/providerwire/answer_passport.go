package providerwire

import (
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/answerpassport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// HistoricalBehavior projects only immutable authorized numeric identity.
func HistoricalBehavior(b *answerpassport.HistoricalBehavior) *wire.HistoricalBehavior {
	return projectPointer(b, func(b answerpassport.HistoricalBehavior) wire.HistoricalBehavior { return wire.HistoricalBehavior(b) })
}

// HistoricalBehaviorFrom restores numeric identity without rebuilding current behavior.
func HistoricalBehaviorFrom(b *wire.HistoricalBehavior) *answerpassport.HistoricalBehavior {
	return projectPointer(b, func(b wire.HistoricalBehavior) answerpassport.HistoricalBehavior {
		return answerpassport.HistoricalBehavior(b)
	})
}

// NativeRuntime projects journal-reported values without upgrading requested settings.
func NativeRuntime(r *answerpassport.NativeRuntime) *wire.NativeRuntime {
	return projectPointer(r, func(r answerpassport.NativeRuntime) wire.NativeRuntime { return wire.NativeRuntime(r) })
}

// NativeRuntimeFrom restores values for the existing pinned journal validation.
func NativeRuntimeFrom(r *wire.NativeRuntime) *answerpassport.NativeRuntime {
	return projectPointer(r, func(r wire.NativeRuntime) answerpassport.NativeRuntime { return answerpassport.NativeRuntime(r) })
}

func answerPassport(p answerpassport.Passport) wire.AnswerPassport {
	return wire.AnswerPassport{V: p.V, Route: p.Route, Coverage: p.Coverage, Executor: p.Executor, RequestedModel: p.RequestedModel, RequestedEffort: p.RequestedEffort, ReportedModel: p.ReportedModel, ReportedEffort: p.ReportedEffort, RuntimeVerified: p.RuntimeVerified, RuntimeEvidence: string(p.RuntimeEvidence), BehaviorVersion: p.BehaviorVersion, BehaviorEvidence: string(p.BehaviorEvidence), ProfileID: p.ProfileID, ProfileVersion: p.ProfileVersion, SourceID: p.SourceID, SourceVersion: p.SourceVersion, ProfileMode: p.ProfileMode, PackageDelivery: p.PackageDelivery, ContextRevisionID: p.ContextRevisionID, ContextMode: p.ContextMode, Channel: p.Channel, ChannelEvidence: string(p.ChannelEvidence), Limitations: p.Limitations}
}

func answerPassportFrom(p wire.AnswerPassport) answerpassport.Passport {
	return answerpassport.Passport{V: p.V, Route: p.Route, Coverage: p.Coverage, Executor: p.Executor, RequestedModel: p.RequestedModel, RequestedEffort: p.RequestedEffort, ReportedModel: p.ReportedModel, ReportedEffort: p.ReportedEffort, RuntimeVerified: p.RuntimeVerified, RuntimeEvidence: answerpassport.Evidence(p.RuntimeEvidence), BehaviorVersion: p.BehaviorVersion, BehaviorEvidence: answerpassport.Evidence(p.BehaviorEvidence), ProfileID: p.ProfileID, ProfileVersion: p.ProfileVersion, SourceID: p.SourceID, SourceVersion: p.SourceVersion, ProfileMode: p.ProfileMode, PackageDelivery: p.PackageDelivery, ContextRevisionID: p.ContextRevisionID, ContextMode: p.ContextMode, Channel: p.Channel, ChannelEvidence: answerpassport.Evidence(p.ChannelEvidence), Limitations: p.Limitations}
}

// NativeDelivery projects retained exact-input evidence without normalizing its claims.
func NativeDelivery(r *answerpassport.NativeDelivery) *wire.NativeDelivery {
	return projectPointer(r, func(r answerpassport.NativeDelivery) wire.NativeDelivery {
		return wire.NativeDelivery{V: r.V, TaskID: r.TaskID, HostCommandID: r.HostCommandID, SessionID: r.SessionID, NativeSessionID: r.NativeSessionID, NativeTurnID: r.NativeTurnID, ScopeDigest: r.ScopeDigest, Passport: answerPassport(r.Passport)}
	})
}

// NativeDeliveryFrom restores exact evidence for domain validation before persistence.
func NativeDeliveryFrom(r *wire.NativeDelivery) *answerpassport.NativeDelivery {
	return projectPointer(r, func(r wire.NativeDelivery) answerpassport.NativeDelivery {
		return answerpassport.NativeDelivery{V: r.V, TaskID: r.TaskID, HostCommandID: r.HostCommandID, SessionID: r.SessionID, NativeSessionID: r.NativeSessionID, NativeTurnID: r.NativeTurnID, ScopeDigest: r.ScopeDigest, Passport: answerPassportFrom(r.Passport)}
	})
}
