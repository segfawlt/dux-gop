//go:build !linux

package gops

import "github.com/duxlabs-dev/dux-gop/models"

func (self *GopsUtil) GetPower() (*models.PowerInfo, error) {
	return &models.PowerInfo{Available: false}, nil
}

func (self *GopsUtil) hasSystemBattery() bool { return false }
