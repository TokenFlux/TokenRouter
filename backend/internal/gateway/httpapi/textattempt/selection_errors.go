package textattempt

// selection_errors.go presents text selection failures using authenticated
// group data and client-visible model names.
// Selection error diagnosis needs the authenticated group and client-visible
// model while compatible attempts may have different execution targets. HTTP
// adapters mark model and feature denials locally, retain request context when
// present, and choose Google or generic business presentation before the
// attempt loop continues.

// derefGroupID returns the pointed-to group identifier or zero for absence.
// Callers use zero as the missing-group value in session operations; positive
// group validation remains with request admission.
func derefGroupID(value *int64) int64 {
	if value == nil {
		return 0
	}
	return *value
}
