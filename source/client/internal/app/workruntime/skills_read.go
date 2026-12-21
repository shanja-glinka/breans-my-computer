package workruntime

import (
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// A retry shape deliberately omits request_id: a corrected request needs a new id. Index versions, task result digests,
// source versions and packet versions are separate, so every suggested retry starts without a version or cursor.
type nativeReadRetry struct {
	Operation  work.NativeReadOperation `json:"operation,omitempty"`
	Kind       string                   `json:"kind,omitempty"`
	ItemID     string                   `json:"item_id,omitempty"`
	SourceKind work.NativeSourceKind    `json:"source_kind,omitempty"`
	SourceID   string                   `json:"source_id,omitempty"`
}

func nativeReadRefusal(response workskillv1.Response, in work.ReadNativeInput, err error) workskillv1.Response {
	field, target := "source_id", in.SourceID
	_, inputCorrection := errors.AsType[work.NativeReadInputError](err)
	restartSameRead := inputCorrection || work.RefusalCode(err) == work.NativeReadStaleCode
	if in.Operation == work.NativeReadResultPacket {
		field, target = "item_id", in.ItemID
	}
	if invalid, ok := errors.AsType[work.NativeReadInputError](err); ok {
		field, target = invalid.Field, invalid.TargetID
	} else if work.RefusalCode(err) == work.NativeReadStaleCode {
		field = "version"
	}
	response = refusalResponse(response, err, workskillv1.OperationRead, field, target)
	retry := nativeReadRetry{Operation: in.Operation}
	tool := workskillv1.OperationRead
	acceptanceOnly := in.Operation == work.NativeReadResultPacket && errors.Is(err, work.ErrForbidden)
	switch in.Operation {
	case work.NativeReadSource:
		if restartSameRead && in.SourceKind != "" && in.SourceID != "" {
			retry.SourceKind, retry.SourceID = in.SourceKind, in.SourceID
		} else {
			retry.Operation = work.NativeListSources
		}
	case work.NativeReadResultPacket:
		switch {
		case acceptanceOnly:
			retry.Operation = work.NativeListSources
			response.Recovery = []string{"read_result_packet is only for a part currently waiting for your acceptance; it is not the general prior-result reader", "discover an authorized result with list_sources, then read_source using its exact Kind and ID"}
		case restartSameRead && in.ItemID != "":
			retry.ItemID = in.ItemID
		default:
			retry.Operation = work.NativeListSources
		}
	case work.NativeListParticipants, work.NativeListTasks:
		// work_list and work_read share the same typed kernel reads. Both spellings below are supported by work_list.
		tool, retry.Operation, retry.Kind = workskillv1.OperationWorkList, "", "items"
		if in.Operation == work.NativeListParticipants {
			retry.Kind = "participants"
		}
	}
	if !acceptanceOnly {
		response.Recovery = []string{"use the retry tool and selector arguments in data with a new request_id; the Work core will validate source access", "the retry starts without version or cursor; for further pages copy only that same read's returned Version and NextCursor, never an index or task version"}
		if retry.Operation == work.NativeListSources && !restartSameRead {
			response.Recovery = []string{"the requested source is not available to this attempt; do not repeat the same source read with another request_id", "use the selector-free list_sources call in data to discover authorized exact Kind/ID values; work_list can identify current tasks but does not grant access to an unrelated result"}
		}
	}
	response.Data = mustJSON(struct {
		Tool                 string          `json:"tool"`
		Retry                nativeReadRetry `json:"retry"`
		NewRequestIDRequired bool            `json:"new_request_id_required"`
	}{tool, retry, true})
	return response
}
