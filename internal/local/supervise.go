package local

import (
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/pid1io/plan/internal/mdns"
)

// Supervise is the background process: it runs the app, restarts it when it
// exits, and answers mDNS queries for <name>.local. Started as
// `pid1plan __supervise <state file>` with stdout/stderr on the log file.
func Supervise(statefile string) error {
	log.SetPrefix("[pid1 Plan] ")
	s, err := readStateFile(statefile)
	if err != nil {
		return err
	}
	s.SupervisorPID = os.Getpid()
	_ = s.save()

	if ip := mdns.LANIP(); ip != nil {
		r := &mdns.Responder{Name: s.MDNSName, IP: ip}
		if err := r.Start(); err != nil {
			log.Printf("mDNS responder unavailable (%v); %s will not resolve", err, s.MDNSName)
		} else {
			log.Printf("answering mDNS for %s -> %s", s.MDNSName, ip)
			defer r.Close()
		}
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)

	backoff := time.Second
	for {
		cmd := exec.Command(s.Command[0], s.Command[1:]...)
		cmd.Dir = s.Dir
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		started := time.Now()
		if err := cmd.Start(); err != nil {
			log.Printf("start failed: %v", err)
		} else {
			s.AppPID = cmd.Process.Pid
			_ = s.save()
			log.Printf("app started (pid %d)", s.AppPID)
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case <-stop:
				log.Printf("stopping app")
				_ = terminate(cmd.Process.Pid)
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					_ = cmd.Process.Kill()
				}
				return nil
			case err := <-done:
				log.Printf("app exited: %v", err)
			}
		}
		if time.Since(started) > 30*time.Second {
			backoff = time.Second
		}
		log.Printf("restarting in %s", backoff)
		select {
		case <-stop:
			return nil
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func readStateFile(p string) (*State, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var s State
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	return &s, nil
}
