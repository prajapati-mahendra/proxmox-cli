package ssh

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestCheckRequiresCredentials(t *testing.T) {
	err := Check(context.Background(), Options{Host: "10.0.0.5", User: "ubuntu"})
	if err == nil || !strings.Contains(err.Error(), "needs a host, user, and password") {
		t.Errorf("err = %v", err)
	}
}

func TestCheckUnreachableReportsWithoutPassword(t *testing.T) {
	err := Check(context.Background(), Options{
		Host: "127.0.0.1", Port: 1, User: "ubuntu", Password: "hunter2-secret", Timeout: 10 * time.Millisecond,
	})
	if err == nil {
		t.Fatal("expected error for closed port")
	}
	if strings.Contains(err.Error(), "hunter2-secret") {
		t.Errorf("error leaks password: %v", err)
	}
}
