package setup

import (
	"time"

	"github.com/shtmthw/clipfinder/internal/config"
)

func timeDur(d config.Duration) time.Duration { return time.Duration(d) }
