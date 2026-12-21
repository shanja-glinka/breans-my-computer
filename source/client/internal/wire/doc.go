// Package wire holds the transport-neutral pieces shared by every private
// service contract of IMPL-044 (G5): the contract version, the error body
// and the stable error codes. Versioned DTO packages live beneath it
// (admissionv1, permitv1, agentsv1, mediabindv1, orchv1, hostv1,
// msgeventsv1, peerv1). The whole tree depends only on the standard library so that
// two services can share a contract without importing each other's
// adapters (07-SERVICE-BOUNDARIES §2).
package wire
