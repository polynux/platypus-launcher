package app

import (
	"os"
	"testing"

	"platypus/internal/testenv"
)

func TestMain(m *testing.M) { os.Exit(testenv.RunTests(m)) }
