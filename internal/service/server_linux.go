package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func (c Client) prepare() error {
	for _, dir := range []string{filepath.Dir(c.dir()), c.dir()} {
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0022 != 0 {
			return fmt.Errorf("后台目录必须由当前用户独占写入：%s", dir)
		}
	}
	return os.Chmod(c.dir(), 0700)
}

func (c Client) spawn() error {
	if err := c.prepare(); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(c.dir(), "service.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(exe, "-root", c.Root, "service", "run")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Dir = c.Root
	cmd.Stdout, cmd.Stderr = log, log
	if err = cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func (c Client) stopped() bool {
	f, err := os.Open(c.dir())
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	defer f.Close()
	return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) == nil
}

func (c Client) serve(parent context.Context) error {
	if err := c.prepare(); err != nil {
		return err
	}
	lock, err := os.Open(c.dir())
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return errors.New("该数据目录已有后台服务")
	}
	if fi, e := os.Lstat(c.socket()); e == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return errors.New("后台套接字路径被其他文件占用")
		}
		if err = os.Remove(c.socket()); err != nil {
			return err
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	h, err := newHost(ctx, c.Root)
	if err != nil {
		return err
	}
	defer h.close()
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: c.socket(), Net: "unix"})
	if err != nil {
		return err
	}
	defer listener.Close()
	if err = os.Chmod(c.socket(), 0600); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	defer stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			cancel()
			return err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer conn.Close()
			done := context.AfterFunc(ctx, func() { conn.Close() })
			defer done()
			conn.SetDeadline(time.Now().Add(60 * time.Second))
			var q Request
			if json.NewDecoder(io.LimitReader(conn, 192<<20)).Decode(&q) != nil {
				return
			}
			if hasStreamingUpload(q) {
				_ = conn.SetDeadline(time.Time{})
			}
			if q.Action == "shutdown" {
				_ = json.NewEncoder(conn).Encode(response{})
				cancel()
				return
			}
			val, e := h.handle(q)
			var reply response
			if e == nil {
				reply.Value, e = json.Marshal(val)
			}
			if e != nil {
				reply.Error = e.Error()
			}
			_ = json.NewEncoder(conn).Encode(reply)
		}()
	}
}
