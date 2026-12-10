package repositorylocation

import (
	"context"
	domainlocation "family-assistant/internal/domain/location"
	interfacelocation "family-assistant/internal/interfaces/location"
	"family-assistant/utils"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type repo struct {
	DB *gorm.DB
}

const (
	orderByName         = "name ASC"
	whereCodeNotDeleted = "code = ? AND deleted_at IS NULL"
)

func firstByCode[T any](ctx context.Context, db *gorm.DB, code string) (ret T, err error) {
	err = db.WithContext(ctx).Where(whereCodeNotDeleted, code).First(&ret).Error
	return
}

func NewLocationRepo(db *gorm.DB) interfacelocation.RepoLocationInterface {
	return &repo{DB: db}
}

func (r *repo) ListProvinces(ctx context.Context) (ret []domainlocation.Province, err error) {
	err = r.DB.WithContext(ctx).Where("deleted_at IS NULL").Order(orderByName).Find(&ret).Error
	return
}

func (r *repo) ListCitiesByProvince(ctx context.Context, provinceCode string) (ret []domainlocation.City, err error) {
	err = r.DB.WithContext(ctx).Where("province_code = ? AND deleted_at IS NULL", provinceCode).Order(orderByName).Find(&ret).Error
	return
}

func (r *repo) ListDistrictsByCity(ctx context.Context, cityCode string) (ret []domainlocation.District, err error) {
	err = r.DB.WithContext(ctx).Where("city_code = ? AND deleted_at IS NULL", cityCode).Order(orderByName).Find(&ret).Error
	return
}

func (r *repo) ListVillagesByDistrict(ctx context.Context, districtCode string) (ret []domainlocation.Village, err error) {
	err = r.DB.WithContext(ctx).Where("district_code = ? AND deleted_at IS NULL", districtCode).Order(orderByName).Find(&ret).Error
	return
}

func (r *repo) GetProvinceByCode(ctx context.Context, code string) (domainlocation.Province, error) {
	return firstByCode[domainlocation.Province](ctx, r.DB, code)
}

func (r *repo) GetCityByCode(ctx context.Context, code string) (domainlocation.City, error) {
	return firstByCode[domainlocation.City](ctx, r.DB, code)
}

func (r *repo) GetDistrictByCode(ctx context.Context, code string) (domainlocation.District, error) {
	return firstByCode[domainlocation.District](ctx, r.DB, code)
}

func (r *repo) UpsertProvinces(ctx context.Context, items []domainlocation.Province) error {
	return r.upsert(ctx, "code", items)
}

func (r *repo) UpsertCities(ctx context.Context, items []domainlocation.City) error {
	return r.upsert(ctx, "code", items)
}

func (r *repo) UpsertDistricts(ctx context.Context, items []domainlocation.District) error {
	return r.upsert(ctx, "code", items)
}

func (r *repo) UpsertVillages(ctx context.Context, items []domainlocation.Village) error {
	return r.upsert(ctx, "code", items)
}

func (r *repo) CreateSyncJob(ctx context.Context, job *domainlocation.SyncJob) error {
	return r.DB.WithContext(ctx).Create(job).Error
}

func (r *repo) UpdateSyncJob(ctx context.Context, job *domainlocation.SyncJob) error {
	return r.DB.WithContext(ctx).Save(job).Error
}

func (r *repo) GetSyncJobByID(ctx context.Context, id string) (ret domainlocation.SyncJob, err error) {
	err = r.DB.WithContext(ctx).Where("id = ?", id).First(&ret).Error
	return
}

func (r *repo) GetActiveSyncJob(ctx context.Context) (ret domainlocation.SyncJob, err error) {
	err = r.DB.WithContext(ctx).
		Where("status IN ?", []string{"queued", "running"}).
		Order("created_at ASC").
		First(&ret).Error
	return
}

func (r *repo) FailActiveSyncJobs(ctx context.Context, message string) error {
	now := time.Now()
	return r.DB.WithContext(ctx).Model(&domainlocation.SyncJob{}).
		Where("status IN ?", []string{"queued", "running"}).
		Updates(map[string]any{
			"status":        "failed",
			"message":       "Location sync interrupted",
			"error_message": message,
			"finished_at":   now,
			"updated_at":    now,
		}).Error
}

func (r *repo) upsert(ctx context.Context, conflictColumn string, values any) error {
	switch items := values.(type) {
	case []domainlocation.Province:
		return upsertRows(ctx, r, conflictColumn, items, []string{"name", "updated_at", "deleted_at"},
			func(p *domainlocation.Province) (*string, *time.Time, **time.Time) {
				return &p.ID, &p.CreatedAt, &p.UpdatedAt
			})
	case []domainlocation.City:
		return upsertRows(ctx, r, conflictColumn, items, []string{"province_code", "name", "updated_at", "deleted_at"},
			func(c *domainlocation.City) (*string, *time.Time, **time.Time) {
				return &c.ID, &c.CreatedAt, &c.UpdatedAt
			})
	case []domainlocation.District:
		return upsertRows(ctx, r, conflictColumn, items, []string{"city_code", "name", "updated_at", "deleted_at"},
			func(d *domainlocation.District) (*string, *time.Time, **time.Time) {
				return &d.ID, &d.CreatedAt, &d.UpdatedAt
			})
	case []domainlocation.Village:
		return upsertRows(ctx, r, conflictColumn, items, []string{"district_code", "name", "updated_at", "deleted_at"},
			func(v *domainlocation.Village) (*string, *time.Time, **time.Time) {
				return &v.ID, &v.CreatedAt, &v.UpdatedAt
			})
	default:
		return nil
	}
}

// upsertRows fills missing ids and timestamps, then upserts items on conflictColumn.
func upsertRows[T any](ctx context.Context, r *repo, conflictColumn string, items []T, updateColumns []string, fields func(*T) (*string, *time.Time, **time.Time)) error {
	now := time.Now()
	for i := range items {
		id, createdAt, updatedAt := fields(&items[i])
		if *id == "" {
			*id = utils.CreateUUID()
		}
		if createdAt.IsZero() {
			*createdAt = now
		}
		*updatedAt = &now
	}
	return r.DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: conflictColumn}},
		DoUpdates: clause.AssignmentColumns(updateColumns),
	}).Create(&items).Error
}
