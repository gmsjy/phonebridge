//go:build windows && 386

package wasapi

func onPropertyValueChanged(this *comObject, id *uint16, k0, k1, k2, k3, k4 uintptr) uintptr {
	return uintptr(sOK)
}
