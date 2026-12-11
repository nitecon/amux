package amuxruntime

import (
	"context"
	"io"
	"testing"
)

func TestOperationParserHonorsTerminator(t *testing.T) {
	pos, err := parseOperation(context.Background(), commandFlags("messages send", io.Discard), []string{"recipient", "--", "--literal"})
	if err != nil || len(pos) != 2 || pos[1] != "--literal" {
		t.Fatalf("pos=%v err=%v", pos, err)
	}
	if _, err := parseOperation(context.Background(), commandFlags("messages send", io.Discard), []string{"recipient", "--unknown"}); err == nil {
		t.Fatal("unknown flag accepted")
	}
}
