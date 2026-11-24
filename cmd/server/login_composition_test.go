package main

import (
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
)

func TestLoginBudgetLeavesResponseTime(t *testing.T) {
	if api.LoginRequestTimeout <= 0 || serverWriteTimeout-api.LoginRequestTimeout < 5*time.Second {
		t.Fatal("login request budget must leave five seconds for the response")
	}
}
