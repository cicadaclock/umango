// Package data holds the master.mdb tables that the application reads, loaded into memory once.
package data

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/cicadaclock/umango/internal/db"
	"golang.org/x/sync/errgroup"
)

// skill_data rarity values of the skills that upgrade another skill
const (
	skillRarityWhite = 1
	skillRarityGold  = 2
)

// DataStore holds the master.mdb lookup tables in memory
type DataStore struct {
	// Card ID to chara ID
	cardData map[int]int
	// Succession relation type to affinity points
	successionRelations map[int]int
	// Chara ID to the succession relation types that include the chara
	successionRelationMembers map[int][]int
	// Factor ID to factor type
	factorType map[int]int
	// Raw score ID to base score
	ttRawScores map[int]int
	// Race instance ID to course distance in meters
	courseDistances map[int]int
	// Skill ID to skill point cost before any hint discount
	skillNeedPoints map[int]int
	// Skill ID to rarity
	skillRarities map[int]int

	// Skill ID to skill name
	skillNames map[int]string
	// Factor ID to factor name
	factorNames map[int]string
	// Card ID to chara title and name
	veteranCardId map[int]string
	// Chara ID to chara name
	charaNames map[int]string
	// Race track ID to race track name
	raceTrackNames map[int]string

	// Races from which team trials draw
	teamTrialPool []db.TeamTrialRace
	// Combinations of season, weather and ground condition that races draw
	raceConditions []db.RaceCondition
	// Skills that any uma can learn with skill points
	generalSkills []db.GeneralSkill
	// Base scores of a team trial race and the conditions that earn them
	scoreRules []db.ScoreRule
	// Skills that a career can buy, ordered by group, tier and rarity
	purchasableSkills []db.PurchasableSkill
	// Skill ID to index in purchasableSkills
	purchasableIndex map[int]int
	// Skills that each card offers, ordered by card and talent level
	availableSkills []db.AvailableSkill
	// Rank score band of each final grade in ascending order
	singleModeRanks []db.SingleModeRank
	// Skill ID to its rank score grade
	skillGrades map[int]db.SkillGrade
}

// Init opens master.mdb and loads every lookup table into memory concurrently
func Init() (*DataStore, error) {
	dataStore := DataStore{}
	var err error

	db, err := db.Open()
	if err != nil {
		return &dataStore, fmt.Errorf("opening master.mdb: %w", err)
	}
	defer db.SqlDB.Close()

	var g errgroup.Group
	g.Go(func() (err error) { dataStore.cardData, err = db.CardData(); return })
	g.Go(func() (err error) { dataStore.successionRelations, err = db.SuccessionRelations(); return })
	g.Go(func() (err error) { dataStore.successionRelationMembers, err = db.SuccessionRelationMembers(); return })
	g.Go(func() (err error) { dataStore.skillNames, err = db.TextDataSkills(); return })
	g.Go(func() (err error) { dataStore.factorNames, err = db.TextDataFactors(); return })
	g.Go(func() (err error) { dataStore.veteranCardId, err = db.TextDataVeteranCardId(); return })
	g.Go(func() (err error) { dataStore.charaNames, err = db.TextDataCharaName(); return })
	g.Go(func() (err error) { dataStore.raceTrackNames, err = db.TextDataRaceTracks(); return })
	g.Go(func() (err error) { dataStore.factorType, err = db.SuccessionFactors(); return })
	g.Go(func() (err error) { dataStore.ttRawScores, err = db.TeamStadiumRawScores(); return })
	g.Go(func() (err error) { dataStore.courseDistances, err = db.RaceInstanceDistances(); return })
	g.Go(func() (err error) { dataStore.skillNeedPoints, err = db.SkillNeedPoints(); return })
	g.Go(func() (err error) { dataStore.skillRarities, err = db.SkillRarities(); return })
	g.Go(func() (err error) { dataStore.teamTrialPool, err = db.TeamTrialPool(); return })
	g.Go(func() (err error) { dataStore.raceConditions, err = db.RaceConditions(); return })
	g.Go(func() (err error) { dataStore.generalSkills, err = db.GeneralSkills(); return })
	g.Go(func() (err error) { dataStore.scoreRules, err = db.ScoreRules(); return })
	g.Go(func() (err error) { dataStore.purchasableSkills, err = db.PurchasableSkills(); return })
	g.Go(func() (err error) { dataStore.availableSkills, err = db.AvailableSkillSets(); return })
	g.Go(func() (err error) { dataStore.singleModeRanks, err = db.SingleModeRanks(); return })
	g.Go(func() (err error) { dataStore.skillGrades, err = db.SkillGrades(); return })
	if err := g.Wait(); err != nil {
		return &dataStore, fmt.Errorf("load db data: %w", err)
	}
	dataStore.purchasableIndex = make(map[int]int, len(dataStore.purchasableSkills))
	for i := range dataStore.purchasableSkills {
		dataStore.purchasableIndex[dataStore.purchasableSkills[i].Id] = i
	}

	return &dataStore, nil
}

// TotalSkillPoints returns the skill point cost of learned skills before any hint discount. A gold
// skill includes the cost of the white skill that it upgrades, and a double circle skill includes
// the cost of its single circle form.
func (dataStore *DataStore) TotalSkillPoints(skillIds []int) int {
	total := 0
	for _, id := range skillIds {
		total += dataStore.skillNeedPoints[id]
		switch dataStore.skillRarities[id] {
		case skillRarityGold:
			upgraded := id - 1
			if id%10 == 1 {
				upgraded = id + 1
			}
			total += dataStore.skillNeedPoints[upgraded]
		case skillRarityWhite:
			if id%10 == 1 && dataStore.skillRarities[id+1] == skillRarityWhite {
				total += dataStore.skillNeedPoints[id+1]
			}
		}
	}
	return total
}

// SkillName returns the name of a skill ID
func (dataStore *DataStore) SkillName(id int) string {
	return dataStore.skillNames[id]
}

// SkillRarity returns the rarity of a skill ID
func (dataStore *DataStore) SkillRarity(id int) int {
	return dataStore.skillRarities[id]
}

// SkillNames returns the name of each skill ID
func (dataStore *DataStore) SkillNames(ids []int) []string {
	result := make([]string, 0, len(ids))
	for _, id := range ids {
		result = append(result, dataStore.skillNames[id])
	}
	return result
}

// TeamTrialPool returns the races from which team trials draw. The caller must not change them.
func (dataStore *DataStore) TeamTrialPool() []db.TeamTrialRace {
	return dataStore.teamTrialPool
}

// RaceConditions returns the combinations of season, weather and ground condition that races draw.
// The caller must not change them.
func (dataStore *DataStore) RaceConditions() []db.RaceCondition {
	return dataStore.raceConditions
}

// GeneralSkills returns the skills that any uma can learn with skill points. The caller must not
// change them.
func (dataStore *DataStore) GeneralSkills() []db.GeneralSkill {
	return dataStore.generalSkills
}

// ScoreRules returns the base scores of a team trial race and the conditions that earn them. The
// caller must not change them.
func (dataStore *DataStore) ScoreRules() []db.ScoreRule {
	return dataStore.scoreRules
}

// FactorNames returns the name of each factor ID
func (dataStore *DataStore) FactorNames(ids []int) []string {
	result := make([]string, 0, len(ids))
	for _, id := range ids {
		result = append(result, dataStore.factorNames[id])
	}
	return result
}

// FactorClass returns the factor type of each factor ID
func (dataStore *DataStore) FactorClass(ids []int) []int {
	result := make([]int, 0, len(ids))
	for _, id := range ids {
		result = append(result, dataStore.factorType[id])
	}
	return result
}

// TTRawScores returns the base score of each raw score ID
func (dataStore *DataStore) TTRawScores(ids []int) []int {
	result := make([]int, 0, len(ids))
	for _, id := range ids {
		result = append(result, dataStore.ttRawScores[id])
	}
	return result
}

// FactorLevels returns the star level of each factor ID, held in its last two digits
func (dataStore *DataStore) FactorLevels(ids []int) []int {
	result := make([]int, 0, len(ids))
	for _, id := range ids {
		result = append(result, id%100)
	}
	return result
}

// VeteranCardCharaTitle returns the title and name of each card ID, as "[Title] Name"
func (dataStore *DataStore) VeteranCardCharaTitle(veteranCardIds []int) []string {
	names := make([]string, 0, len(veteranCardIds))
	for _, id := range veteranCardIds {
		names = append(names, dataStore.veteranCardId[id])
	}
	return names
}

// VeteranCardChara returns the chara ID of each card ID
func (dataStore *DataStore) VeteranCardChara(veteranCardIds []int) []int {
	ids := make([]int, 0, len(veteranCardIds))
	for _, id := range veteranCardIds {
		charaId := dataStore.cardData[id]
		ids = append(ids, charaId)
	}
	return ids
}

// VeteranCardCharaName returns the chara name of each card ID, without the title
func (dataStore *DataStore) VeteranCardCharaName(veteranCardIds []int) []string {
	names := make([]string, 0, len(veteranCardIds))
	for _, id := range veteranCardIds {
		charaId := dataStore.cardData[id]
		charaName := dataStore.charaNames[charaId]
		names = append(names, charaName)
	}
	return names
}

// CardChara returns the chara ID of a card ID
func (dataStore *DataStore) CardChara(cardId int) int {
	return dataStore.cardData[cardId]
}

// CharaName returns the name of a chara ID
func (dataStore *DataStore) CharaName(charaId int) string {
	return dataStore.charaNames[charaId]
}

// RaceTrackName returns the name of a race track ID
func (dataStore *DataStore) RaceTrackName(raceTrackId int) string {
	return dataStore.raceTrackNames[raceTrackId]
}

// CourseDistance returns the course distance in meters of a race instance ID, or 0 when unknown
func (dataStore *DataStore) CourseDistance(raceInstanceId int) int {
	return dataStore.courseDistances[raceInstanceId]
}

// RelationMembers returns the succession relation types that include a chara ID
func (dataStore *DataStore) RelationMembers(charaId int) []int {
	return dataStore.successionRelationMembers[charaId]
}

// RelationPoint returns the affinity points of a succession relation type
func (dataStore *DataStore) RelationPoint(relationType int) int {
	return dataStore.successionRelations[relationType]
}

// DefaultHintDiscounts is the skill point discount in percent of each hint level, used when the
// career file holds no SKILL_TIPS_RATE
var DefaultHintDiscounts = [6]int{0, 10, 20, 30, 35, 40}

// PurchasableSkill returns a skill that a career can buy with skill points
func (dataStore *DataStore) PurchasableSkill(id int) (db.PurchasableSkill, bool) {
	i, ok := dataStore.purchasableIndex[id]
	if !ok {
		return db.PurchasableSkill{}, false
	}
	return dataStore.purchasableSkills[i], true
}

// PurchasableSkillsByGroup returns the purchasable skills of a group in ascending order of tier,
// then rarity. The caller must not change them.
func (dataStore *DataStore) PurchasableSkillsByGroup(groupId int) []db.PurchasableSkill {
	skills := dataStore.purchasableSkills
	lo, _ := slices.BinarySearchFunc(skills, groupId, func(s db.PurchasableSkill, g int) int { return cmp.Compare(s.GroupId, g) })
	hi, _ := slices.BinarySearchFunc(skills, groupId+1, func(s db.PurchasableSkill, g int) int { return cmp.Compare(s.GroupId, g) })
	return skills[lo:hi:hi]
}

// CardInnateSkills returns the skills that a card offers for purchase at a talent level
func (dataStore *DataStore) CardInnateSkills(cardId, talentLevel int) []int {
	skills := dataStore.availableSkills
	lo, _ := slices.BinarySearchFunc(skills, cardId, func(a db.AvailableSkill, c int) int { return cmp.Compare(a.CardId, c) })
	var ids []int
	for i := lo; i < len(skills) && skills[i].CardId == cardId && skills[i].NeedRank <= talentLevel; i++ {
		ids = append(ids, skills[i].SkillId)
	}
	return ids
}

// FinalGrade returns the final grade of a rank score, clamped to the lowest and highest grades
func (dataStore *DataStore) FinalGrade(rankScore int) int {
	ranks := dataStore.singleModeRanks
	i, _ := slices.BinarySearchFunc(ranks, rankScore, func(r db.SingleModeRank, score int) int {
		return cmp.Compare(r.MaxValue, score)
	})
	return ranks[min(i, len(ranks)-1)].Grade
}

// SkillGrade returns what a skill adds to the rank score of the uma that owns it
func (dataStore *DataStore) SkillGrade(skillId int) db.SkillGrade {
	return dataStore.skillGrades[skillId]
}

// SkillGradeValue returns the skill_data grade_value of a skill
func (dataStore *DataStore) SkillGradeValue(skillId int) int {
	return dataStore.skillGrades[skillId].Value
}

// DiscountedSkillPoints returns what a skill costs after the discount of its hint level and of
// effects such as Fast Learner, rounded down. tipsRate holds the discount in percent of each hint
// level, DefaultHintDiscounts when empty.
func DiscountedSkillPoints(baseCost, hintLevel, effectDiscount int, tipsRate []int) int {
	if len(tipsRate) == 0 {
		tipsRate = DefaultHintDiscounts[:]
	}
	hint := tipsRate[min(max(hintLevel, 0), len(tipsRate)-1)]
	return baseCost * max(0, 100-hint-effectDiscount) / 100
}
