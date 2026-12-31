// Package db reads tables from the game's master.mdb SQLite database.
package db

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// text_data categories that the application reads
const (
	textDataCardId    = 4
	textDataCharaName = 6
	textDataRaceTrack = 31
	textDataSkills    = 47
	textDataFactors   = 147
	textDataTTScore   = 140
	textDataTTBonus   = 148
)

// DB is a read-only connection to master.mdb
type DB struct {
	SqlDB *sql.DB
}

// Open opens a read-only connection to master.mdb at the install path of this platform
func Open() (*DB, error) {
	dbPath, err := DBPath()
	if err != nil {
		return nil, fmt.Errorf("getting master.mdb path: %w", err)
	}
	// master.mdb is static, so immutable skips locking and journal checks
	dsn := "file:" + filepath.ToSlash(dbPath) + "?mode=ro&immutable=1"
	sqlDb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("opening master.mdb at %s: %w", dbPath, err)
	}
	return &DB{SqlDB: sqlDb}, nil
}

// CardData returns the chara ID of each card ID
func (db *DB) CardData() (map[int]int, error) {
	result, err := queryMap[int](db.SqlDB, "SELECT t.id, t.chara_id FROM card_data AS t")
	if err != nil {
		return nil, fmt.Errorf("card_data: %w", err)
	}
	return result, nil
}

// SuccessionRelations returns the affinity points of each succession relation type
func (db *DB) SuccessionRelations() (map[int]int, error) {
	result, err := queryMap[int](db.SqlDB, "SELECT t.relation_type, t.relation_point FROM succession_relation AS t")
	if err != nil {
		return nil, fmt.Errorf("succession_relation: %w", err)
	}
	return result, nil
}

// SuccessionRelationMembers returns the succession relation types that include each chara ID
func (db *DB) SuccessionRelationMembers() (map[int][]int, error) {
	rows, err := db.SqlDB.Query("SELECT t.chara_id, t.relation_type FROM succession_relation_member AS t")
	if err != nil {
		return nil, fmt.Errorf("query succession_relation_member rows: %w", err)
	}
	defer rows.Close()

	result := make(map[int][]int, 200)
	var charaId int
	var relationType int
	for rows.Next() {
		if err := rows.Scan(&charaId, &relationType); err != nil {
			return nil, fmt.Errorf("scanning succession_relation_member rows: %w", err)
		}
		result[charaId] = append(result[charaId], relationType)
	}
	return result, rows.Err()
}

// SuccessionFactors returns the factor type of each factor ID
func (db *DB) SuccessionFactors() (map[int]int, error) {
	result, err := queryMap[int](db.SqlDB, "SELECT t.factor_id, t.factor_type FROM succession_factor AS t")
	if err != nil {
		return nil, fmt.Errorf("succession_factor: %w", err)
	}
	return result, nil
}

// TeamStadiumRawScores returns the base score of each team trial raw score ID
func (db *DB) TeamStadiumRawScores() (map[int]int, error) {
	result, err := queryMap[int](db.SqlDB, "SELECT t.id, t.score FROM team_stadium_raw_score AS t")
	if err != nil {
		return nil, fmt.Errorf("team_stadium_raw_score: %w", err)
	}
	return result, nil
}

// RaceInstanceDistances returns the course distance in meters of each race instance ID
func (db *DB) RaceInstanceDistances() (map[int]int, error) {
	result, err := queryMap[int](db.SqlDB, `SELECT ri.id, rcs.distance FROM race_instance AS ri
		JOIN race AS r ON r.id = ri.race_id
		JOIN race_course_set AS rcs ON rcs.id = r.course_set`)
	if err != nil {
		return nil, fmt.Errorf("race_instance distances: %w", err)
	}
	return result, nil
}

// TeamTrialRace is one race of the team trial pool
type TeamTrialRace struct {
	RaceInstanceId, CourseSetId, RaceTrackId, Distance, Ground, Inout int
}

// RaceCondition is one combination of season, weather and ground condition that a race can draw
type RaceCondition struct {
	Season, Weather, GroundCondition int
	// Weight of this combination among all rows of race_condition
	Rate int
}

// GeneralSkill is one skill that any uma can learn with skill points
type GeneralSkill struct {
	Id int
	// Tiers of one skill share a group
	GroupId int
	// Tier within the group, counted from 1 for the lowest tier
	Tier int
	// A white skill above the lowest tier, whose group also holds its single circle form
	DoubleCircle bool
}

// ScoreRule is one row of team_stadium_raw_score: a base score and the condition that earns it
type ScoreRule struct {
	ConditionType, Value1, Value2, Score int
}

// TeamTrialPool returns the races from which team trials draw, ordered by track and distance.
// master.mdb does not mark this pool. Race group 9 holds three instances of each course, and saved
// team trial results only ever use the third, whose ID is a multiple of 3.
func (db *DB) TeamTrialPool() ([]TeamTrialRace, error) {
	result, err := queryRows(db.SqlDB, `SELECT ri.id, rcs.id, rcs.race_track_id, rcs.distance, rcs.ground, rcs.inout
		FROM race AS r
		JOIN race_instance AS ri ON ri.race_id = r.id
		JOIN race_course_set AS rcs ON rcs.id = r.course_set
		WHERE r."group" = 9 AND ri.id % 3 = 0
		ORDER BY rcs.race_track_id, rcs.distance, rcs.id`,
		func(rows *sql.Rows, r *TeamTrialRace) error {
			return rows.Scan(&r.RaceInstanceId, &r.CourseSetId, &r.RaceTrackId, &r.Distance, &r.Ground, &r.Inout)
		})
	if err != nil {
		return nil, fmt.Errorf("team trial pool: %w", err)
	}
	return result, nil
}

// RaceConditions returns the combinations of season, weather and ground condition that races draw
func (db *DB) RaceConditions() ([]RaceCondition, error) {
	result, err := queryRows(db.SqlDB, "SELECT t.season, t.weather, t.ground, t.rate FROM race_condition AS t WHERE t.rate > 0",
		func(rows *sql.Rows, c *RaceCondition) error {
			return rows.Scan(&c.Season, &c.Weather, &c.GroundCondition, &c.Rate)
		})
	if err != nil {
		return nil, fmt.Errorf("race_condition: %w", err)
	}
	return result, nil
}

// GeneralSkills returns the skills that any uma can learn with skill points: those with a cost and
// an ID in the general range, without uniques, inherited uniques or negative conditions
func (db *DB) GeneralSkills() ([]GeneralSkill, error) {
	result, err := queryRows(db.SqlDB, `SELECT s.id, s.group_id, s.group_rate, s.rarity = 1 AND s.group_rate > 1
		FROM skill_data AS s
		JOIN single_mode_skill_need_point AS n ON n.id = s.id
		WHERE s.id / 100000 = 2 AND s.group_rate > 0
		ORDER BY s.id`,
		func(rows *sql.Rows, s *GeneralSkill) error {
			return rows.Scan(&s.Id, &s.GroupId, &s.Tier, &s.DoubleCircle)
		})
	if err != nil {
		return nil, fmt.Errorf("general skills: %w", err)
	}
	return result, nil
}

// PurchasableSkill is one skill that a career can buy with skill points: white ○ and ◎ skills,
// gold skills and inherited uniques
type PurchasableSkill struct {
	Id, GroupId int
	// Tier within the group, counted from 1 for the lowest tier
	GroupRate int
	// 1 white, 2 gold
	Rarity int
	// Rank score points that owning the skill adds
	GradeValue int
	// Skill point cost before any discount
	NeedPoints    int
	SkillCategory int
	// ability_type_1_1 and ability_type_1_2: 1-5 stat passives, 9 HP recovery, 27 target speed,
	// 28 lane movement, 31 acceleration
	AbilityType1, AbilityType2 int
}

// PurchasableSkills returns every skill that a career can buy with skill points, ordered by group,
// tier and rarity. Negative skills and skills that only events give are left out.
func (db *DB) PurchasableSkills() ([]PurchasableSkill, error) {
	result, err := queryRows(db.SqlDB, `SELECT s.id, s.group_id, s.group_rate, s.rarity, s.grade_value, n.need_skill_point,
			s.skill_category, s.ability_type_1_1, s.ability_type_1_2
		FROM skill_data AS s
		JOIN single_mode_skill_need_point AS n ON n.id = s.id
		WHERE n.solvable_type = 0 AND s.group_rate > 0
		ORDER BY s.group_id, s.group_rate, s.rarity, s.id`,
		func(rows *sql.Rows, s *PurchasableSkill) error {
			return rows.Scan(&s.Id, &s.GroupId, &s.GroupRate, &s.Rarity, &s.GradeValue, &s.NeedPoints,
				&s.SkillCategory, &s.AbilityType1, &s.AbilityType2)
		})
	if err != nil {
		return nil, fmt.Errorf("purchasable skills: %w", err)
	}
	return result, nil
}

// AvailableSkill is one skill that a card offers for purchase from the start of a career once its
// talent level reaches NeedRank
type AvailableSkill struct {
	CardId, SkillId, NeedRank int
}

// AvailableSkillSets returns the skills that each card offers, ordered by card and talent level
func (db *DB) AvailableSkillSets() ([]AvailableSkill, error) {
	result, err := queryRows(db.SqlDB, `SELECT c.id, a.skill_id, a.need_rank
		FROM card_data AS c
		JOIN available_skill_set AS a ON a.available_skill_set_id = c.available_skill_set_id
		ORDER BY c.id, a.need_rank, a.id`,
		func(rows *sql.Rows, a *AvailableSkill) error {
			return rows.Scan(&a.CardId, &a.SkillId, &a.NeedRank)
		})
	if err != nil {
		return nil, fmt.Errorf("available_skill_set: %w", err)
	}
	return result, nil
}

// SingleModeRank is the band of rank score that earns a final grade
type SingleModeRank struct {
	Grade, MinValue, MaxValue int
}

// SingleModeRanks returns the rank score band of each final grade in ascending order
func (db *DB) SingleModeRanks() ([]SingleModeRank, error) {
	result, err := queryRows(db.SqlDB, "SELECT t.id, t.min_value, t.max_value FROM single_mode_rank AS t ORDER BY t.min_value",
		func(rows *sql.Rows, r *SingleModeRank) error {
			return rows.Scan(&r.Grade, &r.MinValue, &r.MaxValue)
		})
	if err != nil {
		return nil, fmt.Errorf("single_mode_rank: %w", err)
	}
	return result, nil
}

// SkillGrade is what a skill adds to the rank score of the uma that owns it
type SkillGrade struct {
	Value, Rarity int
	// The distance type (1 short to 4 long) and running style (1 front to 4 end) that the skill's
	// conditions require, otherwise 0. The aptitude for it scales Value.
	DistanceType, RunningStyle int
}

// SkillGrades returns the rank score grade of every skill, uniques included
func (db *DB) SkillGrades() (map[int]SkillGrade, error) {
	rows, err := db.SqlDB.Query("SELECT t.id, t.grade_value, t.rarity, t.condition_1 || ' ' || t.condition_2 FROM skill_data AS t")
	if err != nil {
		return nil, fmt.Errorf("query skill_data grades: %w", err)
	}
	defer rows.Close()

	result := make(map[int]SkillGrade, 2048)
	var id int
	var grade SkillGrade
	var condition string
	for rows.Next() {
		if err := rows.Scan(&id, &grade.Value, &grade.Rarity, &condition); err != nil {
			return nil, fmt.Errorf("scanning skill_data grades: %w", err)
		}
		grade.DistanceType = conditionDigit(condition, "distance_type==")
		grade.RunningStyle = conditionDigit(condition, "running_style==")
		result[id] = grade
	}
	return result, rows.Err()
}

// conditionDigit returns the digit that follows key in a skill condition, otherwise 0
func conditionDigit(condition, key string) int {
	i := strings.Index(condition, key) + len(key)
	if i < len(key) || i >= len(condition) || condition[i] < '1' || condition[i] > '9' {
		return 0
	}
	return int(condition[i] - '0')
}

// ScoreRules returns the base scores of a team trial race and the conditions that earn them
func (db *DB) ScoreRules() ([]ScoreRule, error) {
	result, err := queryRows(db.SqlDB, `SELECT t.condition_type, t.condition_value_1, t.condition_value_2, t.score
		FROM team_stadium_raw_score AS t`,
		func(rows *sql.Rows, r *ScoreRule) error {
			return rows.Scan(&r.ConditionType, &r.Value1, &r.Value2, &r.Score)
		})
	if err != nil {
		return nil, fmt.Errorf("team_stadium_raw_score rules: %w", err)
	}
	return result, nil
}

// SkillNeedPoints returns the skill point cost of each skill ID, before any hint discount
func (db *DB) SkillNeedPoints() (map[int]int, error) {
	result, err := queryMap[int](db.SqlDB, "SELECT t.id, t.need_skill_point FROM single_mode_skill_need_point AS t")
	if err != nil {
		return nil, fmt.Errorf("single_mode_skill_need_point: %w", err)
	}
	return result, nil
}

// SkillRarities returns the rarity of each skill ID
func (db *DB) SkillRarities() (map[int]int, error) {
	result, err := queryMap[int](db.SqlDB, "SELECT t.id, t.rarity FROM skill_data AS t")
	if err != nil {
		return nil, fmt.Errorf("skill_data: %w", err)
	}
	return result, nil
}

// TextDataSkills returns the name of each skill ID
func (db *DB) TextDataSkills() (map[int]string, error) {
	result, err := db.textData(textDataSkills, 0, 0, false)
	if err != nil {
		return nil, fmt.Errorf("get skills: %w", err)
	}
	return result, nil
}

// TextDataFactors returns the name of each factor ID
func (db *DB) TextDataFactors() (map[int]string, error) {
	result, err := db.textData(textDataFactors, 0, 0, false)
	if err != nil {
		return nil, fmt.Errorf("get factors (skill sparks): %w", err)
	}
	return result, nil
}

// TextDataCharaName returns the name of each chara ID
func (db *DB) TextDataCharaName() (map[int]string, error) {
	result, err := db.textData(textDataCharaName, 0, 0, false)
	if err != nil {
		return nil, fmt.Errorf("get chara id: %w", err)
	}
	return result, nil
}

// TextDataRaceTracks returns the name of each race track ID
func (db *DB) TextDataRaceTracks() (map[int]string, error) {
	result, err := db.textData(textDataRaceTrack, 0, 0, false)
	if err != nil {
		return nil, fmt.Errorf("get race tracks: %w", err)
	}
	return result, nil
}

// TextDataVeteranCardId returns the title and name of each card ID
func (db *DB) TextDataVeteranCardId() (map[int]string, error) {
	result, err := db.textData(textDataCardId, 0, 0, false)
	if err != nil {
		return nil, fmt.Errorf("get card id: %w", err)
	}
	return result, nil
}

// textData returns the text of each index in a text_data category. When maxIndex is above 0,
// only indices between minIndex and maxIndex are read, or only those outside when between is false.
func (db *DB) textData(category, minIndex, maxIndex int, between bool) (map[int]string, error) {
	if minIndex > maxIndex {
		return nil, fmt.Errorf("minimum index larger than max index")
	}

	query := fmt.Sprintf("SELECT t.'index', text FROM text_data AS t WHERE (t.category = %d)", category)
	if maxIndex > 0 {
		if between {
			query += fmt.Sprintf(" AND (t.'index' BETWEEN %d AND %d)", minIndex, maxIndex)
		} else {
			query += fmt.Sprintf(" AND (t.'index' NOT BETWEEN %d AND %d)", minIndex, maxIndex)
		}
	}
	return queryMap[string](db.SqlDB, query)
}

// queryRows runs a query and returns one value per row, each filled by scan
func queryRows[T any](sqlDB *sql.DB, query string, scan func(rows *sql.Rows, value *T) error) ([]T, error) {
	rows, err := sqlDB.Query(query)
	if err != nil {
		return nil, fmt.Errorf("query rows: %w", err)
	}
	defer rows.Close()

	var result []T
	for rows.Next() {
		var value T
		if err := scan(rows, &value); err != nil {
			return nil, fmt.Errorf("scanning rows: %w", err)
		}
		result = append(result, value)
	}
	return result, rows.Err()
}

// queryMap runs a query of two columns and returns the second column keyed by the first
func queryMap[V int | string](sqlDB *sql.DB, query string) (map[int]V, error) {
	rows, err := sqlDB.Query(query)
	if err != nil {
		return nil, fmt.Errorf("query rows: %w", err)
	}
	defer rows.Close()

	result := make(map[int]V, 1024)
	var key int
	var value V
	for rows.Next() {
		if err := rows.Scan(&key, &value); err != nil {
			return nil, fmt.Errorf("scanning rows: %w", err)
		}
		result[key] = value
	}
	return result, rows.Err()
}
