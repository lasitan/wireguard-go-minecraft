//go:build windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2017-2025 WireGuard LLC. All Rights Reserved.
 */

package windows

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/src/core"

	"golang.zx2c4.com/wireguard/src/core/config"

	"golang.org/x/sys/windows/svc"

	"golang.zx2c4.com/wireguard/src/agent"
	tunconf "golang.zx2c4.com/wireguard/src/tunnel/config"
	"golang.zx2c4.com/wireguard/src/tunnel/natgw"
	"golang.zx2c4.com/wireguard/src/tunnel/portfwd"
	"golang.zx2c4.com/wireguard/src/wireguard/conn"
	"golang.zx2c4.com/wireguard/src/wireguard/device"
	"golang.zx2c4.com/wireguard/src/wireguard/ipc"
	"golang.zx2c4.com/wireguard/src/wireguard/tun"
)

// runAsWindowsServiceIfRequested handles SCM startup:
//
//	lasitan-cluster -service INTERFACE
//
// Returns true if this process was (or claimed to be) a Windows service entry.
func runAsWindowsServiceIfRequested() bool {
	if len(os.Args) >= 3 && os.Args[1] == "-service" {
		iface := os.Args[2]
		if err := svc.Run(WindowsServiceName(iface), &wgWindowsService{iface: iface}); err != nil {
			fmt.Fprintf(os.Stderr, "lasitan-cluster: service error: %v\n", err)
			os.Exit(core.ExitSetupFailed)
		}
		return true
	}
	// When launched by SCM without our -service args, IsWindowsService is true
	// but we cannot know the iface — require -service from CreateService.
	return false
}

type wgWindowsService struct {
	iface string
}

func (m *wgWindowsService) Execute(args []string, r <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	changes <- svc.Status{State: svc.StartPending}

	logger := device.NewLogger(device.LogLevelError, fmt.Sprintf("(%s) ", m.iface))
	if os.Getenv("LOG_LEVEL") == "verbose" || os.Getenv("LOG_LEVEL") == "debug" {
		logger = device.NewLogger(device.LogLevelVerbose, fmt.Sprintf("(%s) ", m.iface))
	}

	if err := ensureWintunDLL(); err != nil {
		logger.Errorf("wintun.dll: %v", err)
		return true, 1
	}
	tdev, err := tun.CreateTUN(m.iface, 0)
	if err != nil {
		logger.Errorf("TUN: %v", err)
		return true, 1
	}
	if name, err := tdev.Name(); err == nil {
		m.iface = name
	}

	tcpBind := conn.NewTCPBind().(*conn.TCPBind)
	dev := device.NewDevice(tdev, tcpBind, logger)
	if err := dev.Up(); err != nil {
		logger.Errorf("Up: %v", err)
		_ = tcpBind.Close()
		dev.Close()
		return true, 1
	}

	var gateway *natgw.NatGateway
	fwd := portfwd.NewPortForwardManager(logger)
	var fwdMu sync.Mutex
	agentStop := make(chan struct{})
	if boot, err := agent.LoadBootstrap(); err == nil {
		unlock, err := agent.LockAgentInstance()
		if err != nil {
			logger.Errorf("%v", err)
			_ = tcpBind.Close()
			dev.Close()
			return true, 1
		}
		defer unlock()
		go agent.ConfigLoop(dev, logger, m.iface, &fwd, &fwdMu, boot, agentStop)
	} else if os.Getenv("LASITAN_LEGACY_CONF") == "1" {
		confFile := filepath.Join(config.ConfDir(), m.iface+".conf")
		if _, err := os.Stat(confFile); err == nil {
			result, err := tunconf.ApplyWGConf(dev, logger, m.iface)
			if err != nil {
				logger.Errorf("conf: %v", err)
				_ = tcpBind.Close()
				dev.Close()
				return true, 1
			}
			if result != nil && result.Nat.ToNATClient {
				tcpBind.SetDialToNAT(true)
			}
			if result != nil && result.Nat.ServerMode {
				gateway = natgw.NewNatGateway(logger, m.iface, result.Nat)
				if err := gateway.Start(dev); err != nil {
					logger.Errorf("NAT gateway: %v", err)
					_ = tcpBind.Close()
					dev.Close()
					return true, 1
				}
				dev.SetNatClientHandler(func(pk device.NoisePublicKey) {
					gateway.RegisterClient(pk)
				})
			}
			_ = fwd.StartFromPeers(result.Peers)
		}
	}

	uapi, err := ipc.UAPIListen(m.iface)
	if err != nil {
		logger.Errorf("UAPI: %v", err)
		close(agentStop)
		if gateway != nil {
			gateway.Close(dev)
		}
		_ = tcpBind.Close()
		dev.Close()
		return true, 1
	}

	go func() {
		for {
			c, err := uapi.Accept()
			if err != nil {
				return
			}
			go dev.IpcHandle(c)
		}
	}()

	changes <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}

loop:
	for {
		select {
		case c := <-r:
			switch c.Cmd {
			case svc.Interrogate:
				changes <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				break loop
			default:
				continue loop
			}
		case <-dev.Wait():
			break loop
		}
	}

	changes <- svc.Status{State: svc.StopPending}
	close(agentStop)
	// SCM gives a service 30s to stop; a close blocked by traffic in flight
	// would blow that budget and fail the upgrade, so bound the teardown.
	if !core.RunWithTimeout(5*time.Second, func() {
		_ = tcpBind.Close()
		if gateway != nil {
			gateway.Close(dev)
		}
		fwdMu.Lock()
		if fwd != nil {
			fwd.Close()
		}
		fwdMu.Unlock()
		_ = uapi.Close()
		dev.Close()
	}) {
		fmt.Fprintln(os.Stderr, "lasitan-cluster: shutdown timed out, exiting anyway")
	}
	time.Sleep(200 * time.Millisecond)
	changes <- svc.Status{State: svc.Stopped}
	return false, 0
}
