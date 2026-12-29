package gops_handler

import (
	"context"

	"github.com/danielgtaylor/huma/v2"
	"github.com/duxlabs-dev/dux-go/httpapi"
	"github.com/duxlabs-dev/dux-go/log"
	"github.com/duxlabs-dev/dux-gop/models"
)

type PowerResponse struct {
	Body *models.PowerInfo
}

func (self *HandlerGroup) Power(ctx context.Context, _ *httpapi.EmptyInput) (*PowerResponse, error) {
	powerInfo, err := self.srv.Gops.GetPower()
	if err != nil {
		log.Error("Error getting power info")
		return nil, huma.Error500InternalServerError("Unable to retrieve power info")
	}

	return &PowerResponse{Body: powerInfo}, nil
}
