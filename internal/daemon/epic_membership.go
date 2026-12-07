package daemon

// ClearParentIf removes a child only from the epic the user reviewed.
func (d *Daemon) ClearParentIf(id, expectedParent string) error {
	release, admissionErr := d.ordinaryMutationAdmission(id)
	if admissionErr != nil {
		return admissionErr
	}
	defer release()
	_, err := d.svc.ClearParentIf(id, expectedParent)
	return mapAppError(err)
}
