//go:build !linux

package service

import (
	"context"
	"errors"
)

func (c Client) spawn() error                { return errors.New("请在 Ubuntu 中启动后台服务") }
func (c Client) stopped() bool               { return true }
func (c Client) serve(context.Context) error { return c.spawn() }
