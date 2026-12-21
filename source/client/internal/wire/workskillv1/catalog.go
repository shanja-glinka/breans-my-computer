package workskillv1

// CatalogVersionV1 is the immutable app-owned participant skill contract selected by admission.
const CatalogVersionV1 = "work-participant-v1"

// SkillNamesV1 returns a fresh copy of the exact native participant catalog shared by admission and HostWorker.
func SkillNamesV1() []string {
	return []string{OperationWorkList, OperationRead, OperationReceipt, OperationSend, OperationCondition, OperationPrepare, OperationCancel}
}
