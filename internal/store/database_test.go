package store_test

import (
	"os"
	"testing"

	"github.com/sena-1212/liftoff/internal/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Run(m)) }
