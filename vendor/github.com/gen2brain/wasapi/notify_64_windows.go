//go:build windows && !386

package wasapi

func onPropertyValueChanged(this *comObject, id *uint16, key *propertyKey) uintptr {
	return uintptr(sOK)
}
