package wasapi

import (
	"errors"
	"fmt"
)

type hresult uint32

const (
	sOK      hresult = 0
	sFalse   hresult = 1
	eNotImpl hresult = 0x80004001

	eNoInterface     hresult = 0x80004002
	ePointer         hresult = 0x80004003
	eFail            hresult = 0x80004005
	eAccessDenied    hresult = 0x80070005
	eOutOfMemory     hresult = 0x8007000E
	eInvalidArg      hresult = 0x80070057
	eNotFound        hresult = 0x80070490
	rpcEChangedMode  hresult = 0x80010106
	rpcEDisconnected hresult = 0x80010108

	audclntENotInitialized          hresult = 0x88890001
	audclntEAlreadyInitialized      hresult = 0x88890002
	audclntEWrongEndpointType       hresult = 0x88890003
	audclntEDeviceInvalidated       hresult = 0x88890004
	audclntENotStopped              hresult = 0x88890005
	audclntEBufferTooLarge          hresult = 0x88890006
	audclntEOutOfOrder              hresult = 0x88890007
	audclntEUnsupportedFormat       hresult = 0x88890008
	audclntEInvalidSize             hresult = 0x88890009
	audclntEDeviceInUse             hresult = 0x8889000A
	audclntEBufferOperationPending  hresult = 0x8889000B
	audclntEThreadNotRegistered     hresult = 0x8889000C
	audclntEExclusiveModeNotAllowed hresult = 0x8889000E
	audclntEEndpointCreateFailed    hresult = 0x8889000F
	audclntEServiceNotRunning       hresult = 0x88890010
	audclntEEventhandleNotExpected  hresult = 0x88890011
	audclntEExclusiveModeOnly       hresult = 0x88890012
	audclntEBufdurationPeriodNotEq  hresult = 0x88890013
	audclntEEventhandleNotSet       hresult = 0x88890014
	audclntEIncorrectBufferSize     hresult = 0x88890015
	audclntEBufferSizeError         hresult = 0x88890016
	audclntECPUUsageExceeded        hresult = 0x88890017
	audclntEBufferError             hresult = 0x88890018
	audclntEBufferSizeNotAligned    hresult = 0x88890019
	audclntEInvalidDevicePeriod     hresult = 0x88890020
	audclntEInvalidStreamFlag       hresult = 0x88890021
	audclntEResourcesInvalidated    hresult = 0x88890026
	audclntSBufferEmpty             hresult = 0x08890001
)

var hresultNames = map[hresult]string{
	eNotImpl:                        "E_NOTIMPL",
	eNoInterface:                    "E_NOINTERFACE",
	ePointer:                        "E_POINTER",
	eFail:                           "E_FAIL",
	eAccessDenied:                   "E_ACCESSDENIED",
	eOutOfMemory:                    "E_OUTOFMEMORY",
	eInvalidArg:                     "E_INVALIDARG",
	eNotFound:                       "E_NOTFOUND",
	rpcEChangedMode:                 "RPC_E_CHANGED_MODE",
	rpcEDisconnected:                "RPC_E_DISCONNECTED",
	audclntENotInitialized:          "AUDCLNT_E_NOT_INITIALIZED",
	audclntEAlreadyInitialized:      "AUDCLNT_E_ALREADY_INITIALIZED",
	audclntEWrongEndpointType:       "AUDCLNT_E_WRONG_ENDPOINT_TYPE",
	audclntEDeviceInvalidated:       "AUDCLNT_E_DEVICE_INVALIDATED",
	audclntENotStopped:              "AUDCLNT_E_NOT_STOPPED",
	audclntEBufferTooLarge:          "AUDCLNT_E_BUFFER_TOO_LARGE",
	audclntEOutOfOrder:              "AUDCLNT_E_OUT_OF_ORDER",
	audclntEUnsupportedFormat:       "AUDCLNT_E_UNSUPPORTED_FORMAT",
	audclntEInvalidSize:             "AUDCLNT_E_INVALID_SIZE",
	audclntEDeviceInUse:             "AUDCLNT_E_DEVICE_IN_USE",
	audclntEBufferOperationPending:  "AUDCLNT_E_BUFFER_OPERATION_PENDING",
	audclntEThreadNotRegistered:     "AUDCLNT_E_THREAD_NOT_REGISTERED",
	audclntEExclusiveModeNotAllowed: "AUDCLNT_E_EXCLUSIVE_MODE_NOT_ALLOWED",
	audclntEEndpointCreateFailed:    "AUDCLNT_E_ENDPOINT_CREATE_FAILED",
	audclntEServiceNotRunning:       "AUDCLNT_E_SERVICE_NOT_RUNNING",
	audclntEEventhandleNotExpected:  "AUDCLNT_E_EVENTHANDLE_NOT_EXPECTED",
	audclntEExclusiveModeOnly:       "AUDCLNT_E_EXCLUSIVE_MODE_ONLY",
	audclntEBufdurationPeriodNotEq:  "AUDCLNT_E_BUFDURATION_PERIOD_NOT_EQUAL",
	audclntEEventhandleNotSet:       "AUDCLNT_E_EVENTHANDLE_NOT_SET",
	audclntEIncorrectBufferSize:     "AUDCLNT_E_INCORRECT_BUFFER_SIZE",
	audclntEBufferSizeError:         "AUDCLNT_E_BUFFER_SIZE_ERROR",
	audclntECPUUsageExceeded:        "AUDCLNT_E_CPUUSAGE_EXCEEDED",
	audclntEBufferError:             "AUDCLNT_E_BUFFER_ERROR",
	audclntEBufferSizeNotAligned:    "AUDCLNT_E_BUFFER_SIZE_NOT_ALIGNED",
	audclntEInvalidDevicePeriod:     "AUDCLNT_E_INVALID_DEVICE_PERIOD",
	audclntEInvalidStreamFlag:       "AUDCLNT_E_INVALID_STREAM_FLAG",
	audclntEResourcesInvalidated:    "AUDCLNT_E_RESOURCES_INVALIDATED",
}

// HRESULT is a COM error code returned by Windows.
type HRESULT uint32

// Error returns the name of the code.
func (h HRESULT) Error() string {
	return "wasapi: " + h.name()
}

func (h HRESULT) name() string {
	if n, ok := hresultNames[hresult(h)]; ok {
		return n
	}

	return fmt.Sprintf("HRESULT 0x%08X", uint32(h))
}

type wrapped struct {
	sentinel error
	code     HRESULT
}

func (w wrapped) Error() string { return w.sentinel.Error() + " (" + w.code.name() + ")" }

func (w wrapped) Unwrap() []error { return []error{w.sentinel, w.code} }

// Errors returned for common conditions.
var (
	ErrDeviceInvalidated   = errors.New("wasapi: device invalidated")
	ErrDeviceInUse         = errors.New("wasapi: device in use")
	ErrUnsupportedFormat   = errors.New("wasapi: unsupported format")
	ErrExclusiveNotAllowed = errors.New("wasapi: exclusive mode not allowed")
	ErrNotFound            = errors.New("wasapi: device not found")
	ErrClosed              = errors.New("wasapi: closed")
	ErrPartialFrame        = errors.New("wasapi: partial frame")
	ErrWrongDirection      = errors.New("wasapi: wrong stream direction")
)

func check(r uintptr) error {
	h := hresult(uint32(r))
	if int32(h) >= 0 {
		return nil
	}

	var sentinel error

	switch h {
	case audclntEDeviceInvalidated, audclntEResourcesInvalidated, rpcEDisconnected:
		sentinel = ErrDeviceInvalidated
	case audclntEDeviceInUse:
		sentinel = ErrDeviceInUse
	case audclntEUnsupportedFormat:
		sentinel = ErrUnsupportedFormat
	case audclntEExclusiveModeNotAllowed:
		sentinel = ErrExclusiveNotAllowed
	case eNotFound:
		sentinel = ErrNotFound
	default:
		return HRESULT(h)
	}

	return wrapped{sentinel, HRESULT(h)}
}
