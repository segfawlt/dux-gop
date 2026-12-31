//go:build linux

package gops

import (
	"sync"
	"time"

	"github.com/duxlabs-dev/dux-gop/models"
)

type platformSources struct {
	sockDump     func() ([]sockDiagEntry, error)
	sockDestroys func(emit func(sockDiagEntry)) (stop func(), err error)
	tails        sockTails
	slowChipRead func(dir string) []hwmonReading
	slowChipWait time.Duration
	netNS        func() string

	memModules struct {
		sync.Mutex
		read bool
		info *models.MemoryModulesInfo
		err  error
	}

	powerSupplyRoot string
	powerRead       func(root string) (*models.PowerInfo, error)
	powerReadWait   time.Duration
	powerMaxStale   time.Duration
	powerNow        func() time.Time
	power           struct {
		sync.Mutex
		inflight bool
		done     chan struct{}
		readAt   time.Time
		haveRead bool
		last     *models.PowerInfo
		err      error
	}
}

func defaultPlatformSources() platformSources {
	return platformSources{
		sockDump:        dumpSockets,
		sockDestroys:    listenSockDestroys,
		slowChipRead:    readHwmonReadings,
		slowChipWait:    100 * time.Millisecond,
		netNS:           ownNetNS,
		powerSupplyRoot: defaultPowerSupplyRoot,
		powerReadWait:   defaultPowerReadWait,
		powerMaxStale:   defaultPowerMaxStale,
	}
}

func (self *GopsUtil) closePlatform() { self.tails.close() }
