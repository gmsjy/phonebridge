//go:build windows && arm64

#include "textflag.h"

TEXT floatThunk<>(SB), NOSPLIT|NOFRAME, $0-0
	MOVD  R0, R16
	MOVD  R1, R0
	FMOVS R2, F0
	MOVD  R3, R1
	B     (R16)

TEXT uintFloatThunk<>(SB), NOSPLIT|NOFRAME, $0-0
	MOVD  R0, R16
	MOVD  R1, R0
	MOVD  R2, R1
	FMOVS R3, F0
	MOVD  R4, R2
	B     (R16)

// func floatThunkAddr() uintptr
TEXT ·floatThunkAddr(SB), NOSPLIT, $0-8
	MOVD $floatThunk<>(SB), R0
	MOVD R0, ret+0(FP)
	RET

// func uintFloatThunkAddr() uintptr
TEXT ·uintFloatThunkAddr(SB), NOSPLIT, $0-8
	MOVD $uintFloatThunk<>(SB), R0
	MOVD R0, ret+0(FP)
	RET
