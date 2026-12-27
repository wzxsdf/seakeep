package ratelimit

import (
	"time"
)

// wallClock 生产缺省时钟（retry/circuit/core/route 同款惯例；假实现只在
// internal/testutil，不进生产依赖）。
type wallClock struct{}

func (wallClock) Now() time.Time                         { return time.Now() }
func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }
