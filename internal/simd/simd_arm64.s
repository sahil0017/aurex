#include "textflag.h"

// The assembler has no vector addition or subtraction of floats, so those are fused
// multiplications by V31, which holds ones.

// SUM adds the numbers in V0 to V3 into F0.
#define SUM \
	VFMLA V31.S4, V1.S4, V0.S4 \
	VFMLA V31.S4, V3.S4, V2.S4 \
	VFMLA V31.S4, V2.S4, V0.S4 \
	VDUP  V0.D[1], V1.D2       \
	VFMLA V31.S4, V1.S4, V0.S4 \
	VDUP  V0.S[1], V1.S4       \
	FADDS F1, F0, F0

#define START \
	MOVD  a+0(FP), R0        \
	MOVD  b+8(FP), R1        \
	MOVD  n+16(FP), R2       \
	FMOVS $1.0, F31          \
	VDUP  V31.S[0], V31.S4   \
	VEOR  V0.B16, V0.B16, V0.B16 \
	VEOR  V1.B16, V1.B16, V1.B16 \
	VEOR  V2.B16, V2.B16, V2.B16 \
	VEOR  V3.B16, V3.B16, V3.B16

// func dot(a, b *float32, n int) float32
TEXT ·dot(SB), NOSPLIT, $0-28
	START
loop:
	VLD1.P 64(R0), [V4.S4, V5.S4, V6.S4, V7.S4]
	VLD1.P 64(R1), [V16.S4, V17.S4, V18.S4, V19.S4]
	VFMLA  V4.S4, V16.S4, V0.S4
	VFMLA  V5.S4, V17.S4, V1.S4
	VFMLA  V6.S4, V18.S4, V2.S4
	VFMLA  V7.S4, V19.S4, V3.S4
	SUBS   $16, R2, R2
	BNE    loop
	SUM
	FMOVS  F0, ret+24(FP)
	RET

// func distance(a, b *float32, n int) float32
TEXT ·distance(SB), NOSPLIT, $0-28
	START
loop:
	VLD1.P 64(R0), [V4.S4, V5.S4, V6.S4, V7.S4]
	VLD1.P 64(R1), [V16.S4, V17.S4, V18.S4, V19.S4]
	VFMLS  V31.S4, V16.S4, V4.S4
	VFMLS  V31.S4, V17.S4, V5.S4
	VFMLS  V31.S4, V18.S4, V6.S4
	VFMLS  V31.S4, V19.S4, V7.S4
	VFMLA  V4.S4, V4.S4, V0.S4
	VFMLA  V5.S4, V5.S4, V1.S4
	VFMLA  V6.S4, V6.S4, V2.S4
	VFMLA  V7.S4, V7.S4, V3.S4
	SUBS   $16, R2, R2
	BNE    loop
	SUM
	FMOVS  F0, ret+24(FP)
	RET
