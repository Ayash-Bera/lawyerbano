package db

import (
	"context"

	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *CourseworkStore) RemoveMaterial(ctx context.Context, session identity.Session, id, key string, revision uint64) (coursework.Operation, error) {
	return s.materialChange(ctx, session, id, key, "material_remove", revision, revision, func(ctx context.Context, tx pgx.Tx, material coursework.Material) ([]string, error) {
		_, err := tx.Exec(ctx, `INSERT INTO app.coursework_material_revisions(material_id,batch_id,revision,title,description,published,removed,created_by) VALUES($1,$2,$3,$4,$5,false,true,$6)`, material.ID, material.BatchID, material.Revision+1, material.Title, material.Description, session.Account.ID)
		return nil, err
	})
}
