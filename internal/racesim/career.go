package racesim

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"

	"github.com/cicadaclock/umango/internal/data"
	"github.com/cicadaclock/umango/internal/db"
	"github.com/cicadaclock/umango/internal/veteran"
)

// chara_effect_id of Fast Learner, and the skill point discount in percent that it gives when the
// career file holds no chara_effect_discount
const (
	fastLearnerEffectId        = 7
	fastLearnerDiscountPercent = 10
)

// CareerSnapshot is the live career state that the umango_career Hachimi plugin writes, schema
// version 1. A field that the game no longer has is null in the file and zero here.
type CareerSnapshot struct {
	SchemaVersion  int    `json:"schema_version"`
	CapturedAt     string `json:"captured_at"`
	CapturedAtUnix int64  `json:"captured_at_unix"`
	IsFinalScreen  bool   `json:"is_final_screen"`

	CharaId    int `json:"chara_id"`
	CardId     int `json:"card_id"`
	CharaGrade int `json:"chara_grade"`

	Speed   int `json:"speed"`
	Stamina int `json:"stamina"`
	Power   int `json:"power"`
	Wit     int `json:"wiz"`
	Guts    int `json:"guts"`
	Vital   int `json:"vital"`

	MaxSpeed   int `json:"max_speed"`
	MaxStamina int `json:"max_stamina"`
	MaxPower   int `json:"max_power"`
	MaxWit     int `json:"max_wiz"`
	MaxGuts    int `json:"max_guts"`

	Motivation int `json:"motivation"`
	Fans       int `json:"fans"`
	Rarity     int `json:"rarity"`
	// Running style chosen for races, numbered as in races.RunStyle, 0 when none is chosen
	RaceRunningStyle int `json:"race_running_style"`
	TalentLevel      int `json:"talent_level"`
	Turn             int `json:"turn"`
	SkillPoint       int `json:"skill_point"`
	State            int `json:"state"`
	PlayingState     int `json:"playing_state"`
	ScenarioId       int `json:"scenario_id"`
	RouteId          int `json:"route_id"`

	// Aptitudes from 1 (G) to 8 (S)
	ProperDistanceShort      int `json:"proper_distance_short"`
	ProperDistanceMile       int `json:"proper_distance_mile"`
	ProperDistanceMiddle     int `json:"proper_distance_middle"`
	ProperDistanceLong       int `json:"proper_distance_long"`
	ProperRunningStyleNige   int `json:"proper_running_style_nige"`
	ProperRunningStyleSenko  int `json:"proper_running_style_senko"`
	ProperRunningStyleSashi  int `json:"proper_running_style_sashi"`
	ProperRunningStyleOikomi int `json:"proper_running_style_oikomi"`
	ProperGroundTurf         int `json:"proper_ground_turf"`
	ProperGroundDirt         int `json:"proper_ground_dirt"`

	HasFastLearner bool `json:"has_fast_learner"`
	// Skill point discount in percent of the career's effects, nil when the game did not say
	CharaEffectDiscount *int `json:"chara_effect_discount"`
	// Skill point discount in percent of each hint level, empty when unknown
	SkillTipsRate []int `json:"skill_tips_rate"`

	SkillArray            []CareerSkill        `json:"skill_array"`
	DisableSkillIdArray   []int                `json:"disable_skill_id_array"`
	SkillTipsArray        []CareerSkillTip     `json:"skill_tips_array"`
	CharaEffectIdArray    []int                `json:"chara_effect_id_array"`
	SkillUpgradeInfoArray []CareerSkillUpgrade `json:"skill_upgrade_info_array"`
}

// CareerSkill is one skill that the career's uma owns
type CareerSkill struct {
	SkillId int `json:"skill_id"`
	Level   int `json:"level"`
}

// CareerSkillTip is the hint level of the skills of one rarity of a group
type CareerSkillTip struct {
	GroupId int `json:"group_id"`
	Rarity  int `json:"rarity"`
	Level   int `json:"level"`
}

// CareerSkillUpgrade is the progress toward a condition that upgrades a skill
type CareerSkillUpgrade struct {
	ConditionId  int `json:"condition_id"`
	TotalCount   int `json:"total_count"`
	CurrentCount int `json:"current_count"`
}

// DefaultCareerFilePath returns where the plugin writes the career when no other path is configured
func DefaultCareerFilePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("get user home dir: %w", err)
	}
	return filepath.Join(home, "Documents", "Saved races", "Career", "active_career.json"), nil
}

// LoadCareerSnapshot reads a career file
func LoadCareerSnapshot(path string) (CareerSnapshot, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return CareerSnapshot{}, fmt.Errorf("read career: %w", err)
	}
	s, err := ParseCareerSnapshot(raw)
	if err != nil {
		return CareerSnapshot{}, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return s, nil
}

// ParseCareerSnapshot decodes a career file, or the chara_info of a raw API response with or
// without its data wrapper. The fields that only the plugin derives are filled in.
func ParseCareerSnapshot(raw []byte) (CareerSnapshot, error) {
	var wrapper struct {
		CharaInfo json.RawMessage `json:"chara_info"`
		Data      struct {
			CharaInfo json.RawMessage `json:"chara_info"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &wrapper); err != nil {
		return CareerSnapshot{}, fmt.Errorf("decode career: %w", err)
	}
	switch {
	case len(wrapper.CharaInfo) > 0:
		raw = wrapper.CharaInfo
	case len(wrapper.Data.CharaInfo) > 0:
		raw = wrapper.Data.CharaInfo
	}
	var s CareerSnapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		return CareerSnapshot{}, fmt.Errorf("decode career: %w", err)
	}
	if s.CardId == 0 {
		return CareerSnapshot{}, errors.New("decode career: the career has no card ID")
	}
	if s.CharaId == 0 {
		s.CharaId = s.CardId / 100
	}
	s.HasFastLearner = s.HasFastLearner || slices.Contains(s.CharaEffectIdArray, fastLearnerEffectId)
	return s, nil
}

// EffectDiscount returns the skill point discount in percent of the career's effects
func (s *CareerSnapshot) EffectDiscount() int {
	switch {
	case s.CharaEffectDiscount != nil:
		return *s.CharaEffectDiscount
	case s.HasFastLearner:
		return fastLearnerDiscountPercent
	}
	return 0
}

// ContestantFromCareer returns the contestant that the career's uma makes now. It has no veteran ID,
// so a head-to-head pairing seats it in the slot of the runner that it replaces.
func ContestantFromCareer(s CareerSnapshot, ds *data.DataStore) Contestant {
	charaId := s.CharaId
	if charaId == 0 {
		charaId = ds.CardChara(s.CardId)
	}
	if charaId == 0 {
		charaId = s.CardId / 100
	}
	styles := [4]int{s.ProperRunningStyleNige, s.ProperRunningStyleSenko, s.ProperRunningStyleSashi, s.ProperRunningStyleOikomi}
	style := s.RaceRunningStyle
	if style == 0 {
		style = 1
		for k := range styles {
			if styles[k] > styles[style-1] {
				style = k + 1
			}
		}
	}
	skills := make([]veteran.Skill, len(s.SkillArray))
	for i, skill := range s.SkillArray {
		skills[i] = veteran.Skill{SkillId: skill.SkillId, Level: max(skill.Level, 1)}
	}
	return Contestant{
		CardId:             s.CardId,
		CharaId:            charaId,
		Name:               ds.CharaName(charaId),
		Speed:              s.Speed,
		Stamina:            s.Stamina,
		Power:              s.Power,
		Guts:               s.Guts,
		Wit:                s.Wit,
		RunningStyle:       style,
		Rarity:             s.Rarity,
		TalentLevel:        s.TalentLevel,
		FinalGrade:         ds.FinalGrade(EstimateBaseRankScore(s, ds)),
		Fans:               s.Fans,
		ProperDistance:     [4]int{s.ProperDistanceShort, s.ProperDistanceMile, s.ProperDistanceMiddle, s.ProperDistanceLong},
		ProperRunningStyle: styles,
		ProperGround:       [2]int{s.ProperGroundTurf, s.ProperGroundDirt},
		Skills:             skills,
	}
}

// Rank score points per stat point in each band of 50 stat points up to 1200
var rankScoreStatBands = [24]float64{
	0.5, 0.8, 1, 1.3, 1.6, 1.8, 2.1, 2.4, 2.6, 2.8, 2.9, 3.0,
	3.1, 3.3, 3.4, 3.5, 3.9, 4.1, 4.2, 4.3, 5.2, 5.5, 6.6, 6.8,
}

// Rank score terms fitted to the rank scores of 240 veterans with stats up to 1634
const (
	rankScoreAbove1200Linear    = 8.1
	rankScoreAbove1200Quadratic = 0.006
	rankScoreOffset             = -123
)

// EstimateBaseRankScore estimates the rank score of the career's uma from its stats and skills:
//
//	stats:   each point up to 1200 earns the rate of its band of rankScoreStatBands, and the e points
//	         above 1200 earn 8.1 e + 0.006 e^2 in all
//	uniques: grade_value * (level + 1) / 2
//	others:  grade_value, scaled for a skill that needs a distance or running style by the aptitude
//	         for it: 1.1 at S or A, 0.9 at B or C, 0.8 at D to F, 0.7 at G
//
// plus a fitted offset of -123. Over those 240 veterans the estimate is off by 40 points root mean
// square and 131 at worst, close enough to see when adding skills crosses into another final grade.
func EstimateBaseRankScore(s CareerSnapshot, ds *data.DataStore) int {
	score := float64(rankScoreOffset)
	for _, stat := range [...]int{s.Speed, s.Stamina, s.Power, s.Guts, s.Wit} {
		for band, rate := range rankScoreStatBands {
			score += rate * float64(min(max(stat-band*50, 0), 50))
		}
		e := float64(max(stat-1200, 0))
		score += rankScoreAbove1200Linear*e + rankScoreAbove1200Quadratic*e*e
	}
	total := int(math.Round(score))
	for _, skill := range s.SkillArray {
		total += skillRankScore(&s, ds.SkillGrade(skill.SkillId), skill.Level)
	}
	return total
}

// skillRankScore returns what owning a skill at a level adds to the career uma's rank score
func skillRankScore(s *CareerSnapshot, grade db.SkillGrade, level int) int {
	if grade.Rarity >= 3 && grade.Rarity <= 5 {
		return grade.Value * (max(level, 1) + 1) / 2
	}
	aptitude := 0
	switch {
	case grade.DistanceType >= 1 && grade.DistanceType <= 4:
		aptitude = [4]int{s.ProperDistanceShort, s.ProperDistanceMile, s.ProperDistanceMiddle, s.ProperDistanceLong}[grade.DistanceType-1]
	case grade.RunningStyle >= 1 && grade.RunningStyle <= 4:
		aptitude = [4]int{s.ProperRunningStyleNige, s.ProperRunningStyleSenko, s.ProperRunningStyleSashi, s.ProperRunningStyleOikomi}[grade.RunningStyle-1]
	default:
		return grade.Value
	}
	percent := 70
	switch {
	case aptitude >= 7:
		percent = 110
	case aptitude >= 5:
		percent = 90
	case aptitude >= 2:
		percent = 80
	}
	return (grade.Value*percent + 50) / 100
}

// SkillRole is the kind of effect of a skill, for strategies and display
type SkillRole uint8

const (
	RoleOther SkillRole = iota
	// HP recovery (ability type 9)
	RoleRecovery
	// Target speed (ability type 27)
	RoleSpeed
	// Acceleration (ability type 31)
	RoleAccel
	// Stat passive (ability types 1 to 5)
	RolePassive
)

// SkillOption is one choice of how far up a group to buy
type SkillOption struct {
	// Index of the option in its group: 0 buys nothing and keeps the owned skill
	Tier int
	// Skill that the uma races with, 0 when the option buys nothing and the uma owns no tier
	SkillId int
	Name    string
	// 1 white, 2 gold, 3 to 5 unique, 6 evolved
	Rarity int
	Role   SkillRole
	// Skill points spent beyond the owned skill, after discounts
	Cost int
	// Rank score added beyond the owned skill
	GradeDelta int
	// Hint level of the option's skill, 0 to 5
	HintLevel int
	// Skills bought in the game in order, such as the white skill then the gold skill
	Steps []int
}

// SkillGroup is the choice of one skill group of the career: buy nothing or buy up to a tier
type SkillGroup struct {
	GroupId int
	// Skill of the group that the uma owns, otherwise 0
	OwnedSkillId int
	// Level of the owned skill, 1 when unknown
	OwnedLevel int
	// Options[0] buys nothing, at no cost
	Options []SkillOption
	// Option that the choice must take, -1 when free
	PinnedOption int
	// Forces option 0
	Excluded bool
}

// skillRole returns the kind of effect of a skill's first ability type
func skillRole(abilityType int) SkillRole {
	switch {
	case abilityType == 9:
		return RoleRecovery
	case abilityType == 27:
		return RoleSpeed
	case abilityType == 31:
		return RoleAccel
	case abilityType >= 1 && abilityType <= 5:
		return RolePassive
	}
	return RoleOther
}

// BuildCareerSkillGroups returns the skill groups that the career can buy into, ordered by group
// ID. A group opens through a hint in the skill tips or through the card's own skills at its talent
// level, which count as hint level 0. A white skill opens every white tier of its group, so ○ and ◎
// share the white hint; a gold skill opens every tier up to itself, the white tiers below it at the
// white hint level or 0. Each option buys every tier above the owned one up to its own, at the
// summed discounted cost. A disabled skill ends its group's chain.
func BuildCareerSkillGroups(s CareerSnapshot, ds *data.DataStore) []SkillGroup {
	type hintKey struct{ group, rarity int }
	hints := make(map[hintKey]int, len(s.SkillTipsArray))
	opened := make(map[int]int, len(s.SkillTipsArray))
	open := func(groupId, rarity int) {
		for _, skill := range ds.PurchasableSkillsByGroup(groupId) {
			if skill.Rarity == rarity {
				opened[groupId] = max(opened[groupId], skill.GroupRate)
			}
		}
	}
	for _, tip := range s.SkillTipsArray {
		key := hintKey{tip.GroupId, tip.Rarity}
		hints[key] = max(hints[key], tip.Level)
		open(tip.GroupId, tip.Rarity)
	}
	for _, id := range ds.CardInnateSkills(s.CardId, s.TalentLevel) {
		if skill, ok := ds.PurchasableSkill(id); ok {
			open(skill.GroupId, skill.Rarity)
		}
	}

	groupIds := make([]int, 0, len(opened))
	for groupId := range opened {
		groupIds = append(groupIds, groupId)
	}
	slices.Sort(groupIds)
	discount := s.EffectDiscount()
	groups := make([]SkillGroup, 0, len(groupIds))
	for _, groupId := range groupIds {
		chain := ds.PurchasableSkillsByGroup(groupId)
		group := SkillGroup{GroupId: groupId, OwnedLevel: 1, PinnedOption: -1}
		owned := -1
		for k := range chain {
			if i := slices.IndexFunc(s.SkillArray, func(c CareerSkill) bool { return c.SkillId == chain[k].Id }); i >= 0 {
				owned, group.OwnedSkillId, group.OwnedLevel = k, chain[k].Id, max(s.SkillArray[i].Level, 1)
			}
		}
		base := SkillOption{SkillId: group.OwnedSkillId}
		ownedGrade := 0
		if owned >= 0 {
			base.Name = ds.SkillName(chain[owned].Id)
			base.Rarity = chain[owned].Rarity
			base.Role = skillRole(chain[owned].AbilityType1)
			ownedGrade = skillRankScore(&s, ds.SkillGrade(chain[owned].Id), group.OwnedLevel)
		}
		group.Options = append(group.Options, base)
		cost := 0
		var steps []int
		for k := owned + 1; k < len(chain) && chain[k].GroupRate <= opened[groupId]; k++ {
			skill := &chain[k]
			if slices.Contains(s.DisableSkillIdArray, skill.Id) {
				break
			}
			hint := hints[hintKey{groupId, skill.Rarity}]
			cost += data.DiscountedSkillPoints(skill.NeedPoints, hint, discount, s.SkillTipsRate)
			steps = append(steps, skill.Id)
			group.Options = append(group.Options, SkillOption{
				Tier:       len(group.Options),
				SkillId:    skill.Id,
				Name:       ds.SkillName(skill.Id),
				Rarity:     skill.Rarity,
				Role:       skillRole(skill.AbilityType1),
				Cost:       cost,
				GradeDelta: skillRankScore(&s, ds.SkillGrade(skill.Id), 1) - ownedGrade,
				HintLevel:  hint,
				Steps:      slices.Clone(steps),
			})
		}
		if len(group.Options) > 1 {
			groups = append(groups, group)
		}
	}
	return groups
}
