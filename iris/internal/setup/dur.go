package setup

import (
	"time"

	"github.com/shtmthw/Iris/iris/internal/config"
)

func timeDur(d config.Duration) time.Duration { return time.Duration(d) }
