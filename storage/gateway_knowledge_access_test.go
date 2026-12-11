package storage

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"testing"
)

func TestGatewayKnowledgeAccessCRUDAndConstraints(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, project := range []string{"alpha", "beta"} {
		if err := s.InsertProject(ctx, Project{Ident: project, ChannelName: project, Kind: "adhoc"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		if err := tx.InsertKnowledgeAccess(ctx, "alpha", "opaque://resource", GatewayKnowledgeAccess{Count: 3, BaselineKnown: true}); err != nil {
			return err
		}
		if err := tx.UpsertKnowledgeAccessImport(ctx, "alpha", "opaque://resource", "source", "id", 2); err != nil {
			return err
		}
		if err := tx.UpsertKnowledgeAccessImport(ctx, "alpha", "opaque://resource", "source", "id", 4); err != nil {
			return err
		}
		count, ok, err := tx.KnowledgeAccessImport(ctx, "alpha", "opaque://resource", "source", "id")
		if err != nil || !ok || count != 4 {
			t.Fatalf("import count=%d found=%v err=%v", count, ok, err)
		}
		if changed, err := tx.IncrementKnowledgeAccess(ctx, "alpha", "opaque://resource"); err != nil || !changed {
			t.Fatalf("increment %v %v", changed, err)
		}
		v, ok, err := tx.KnowledgeAccess(ctx, "alpha", "opaque://resource")
		if err != nil || !ok || v.Count != 4 || !v.BaselineKnown {
			t.Fatalf("access=%+v found=%v err=%v", v, ok, err)
		}
		if _, ok, err := tx.KnowledgeAccess(ctx, "beta", "opaque://resource"); err != nil || ok {
			t.Fatalf("other scope found=%v err=%v", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	rollback := errors.New("rollback")
	if err := s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		if _, err := tx.SetKnowledgeAccess(ctx, "alpha", "opaque://resource", GatewayKnowledgeAccess{Count: 8}); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if err := s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		v, _, err := tx.KnowledgeAccess(ctx, "alpha", "opaque://resource")
		if err != nil || v.Count != 4 || !v.BaselineKnown {
			t.Fatalf("rollback %+v %v", v, err)
		}
		if err := tx.InsertKnowledgeAccess(ctx, "missing", "x", GatewayKnowledgeAccess{}); err == nil {
			t.Fatal("missing project accepted")
		}
		if err := tx.UpsertKnowledgeAccessImport(ctx, "alpha", "missing", "s", "id", 1); err == nil {
			t.Fatal("missing aggregate accepted")
		}
		if err := tx.UpsertKnowledgeAccessImport(ctx, "alpha", "opaque://resource", "s", "id", -1); err == nil {
			t.Fatal("negative contribution accepted")
		}
		if _, err := tx.SetKnowledgeAccess(ctx, "alpha", "opaque://resource", GatewayKnowledgeAccess{Count: -1}); err == nil {
			t.Fatal("negative count accepted")
		}
		if _, err := tx.SetKnowledgeAccess(ctx, "alpha", "opaque://resource", GatewayKnowledgeAccess{Count: math.MaxInt64}); err != nil {
			return err
		}
		if _, err := tx.IncrementKnowledgeAccess(ctx, "alpha", "opaque://resource"); err == nil {
			t.Fatal("overflow accepted")
		}
		v, _, err = tx.KnowledgeAccess(ctx, "alpha", "opaque://resource")
		if err != nil || v.Count != math.MaxInt64 {
			t.Fatalf("overflow changed count %+v %v", v, err)
		}
		if changed, err := tx.DeleteKnowledgeAccess(ctx, "alpha", "opaque://resource"); err != nil || !changed {
			t.Fatalf("delete %v %v", changed, err)
		}
		if _, ok, err := tx.KnowledgeAccessImport(ctx, "alpha", "opaque://resource", "source", "id"); err != nil || ok {
			t.Fatalf("contribution after delete found=%v err=%v", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGatewayKnowledgeAccessProjectCascade(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "gateway.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.InsertProject(ctx, Project{Ident: "alpha", ChannelName: "alpha", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	if err := s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		if err := tx.InsertKnowledgeAccess(ctx, "alpha", "uri", GatewayKnowledgeAccess{}); err != nil {
			return err
		}
		return tx.UpsertKnowledgeAccessImport(ctx, "alpha", "uri", "source", "id", 1)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM cursors WHERE project_ident='alpha'; DELETE FROM projects WHERE ident='alpha'`); err != nil {
		t.Fatal(err)
	}
	var access, imports int
	if err := s.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM gateway_knowledge_access),(SELECT count(*) FROM gateway_knowledge_access_imports)`).Scan(&access, &imports); err != nil || access != 0 || imports != 0 {
		t.Fatalf("cascade access=%d imports=%d err=%v", access, imports, err)
	}
}

func TestGatewayKnowledgeAccessMigrationPreservesExistingProject(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gateway.sqlite")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.InsertProject(ctx, Project{Ident: "alpha", ChannelName: "alpha", Kind: "adhoc"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TABLE gateway_knowledge_access_imports; DROP TABLE gateway_knowledge_access; DELETE FROM amux_go_migrations WHERE version=56`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	project, err := s.Project(ctx, "alpha")
	if err != nil || project == nil {
		t.Fatalf("project=%+v err=%v", project, err)
	}
	if err := s.WithGatewayMemoryTx(ctx, func(tx *GatewayMemoryTx) error {
		return tx.InsertKnowledgeAccess(ctx, "alpha", "uri", GatewayKnowledgeAccess{})
	}); err != nil {
		t.Fatal(err)
	}
}
