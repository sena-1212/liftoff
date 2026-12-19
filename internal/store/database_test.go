package store_test

import (
	"github.com/sena-1212/liftoff/internal/store/storetest"
	"os"
	"testing"
)

func TestMain(m *testing.M) { os.Exit(storetest.Run(m)) }
