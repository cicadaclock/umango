package racesim

import (
	"math"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/cicadaclock/umango/internal/data"
	"github.com/cicadaclock/umango/internal/veteran"
)

const careerReadmeExample = `{
  "schema_version": 1,
  "captured_at": "2026-12-31T12:00:00Z",
  "captured_at_unix": 1798718400,
  "is_final_screen": true,
  "chara_id": 1006,
  "card_id": 100602,
  "chara_grade": 0,
  "speed": 1200, "stamina": 800, "power": 900, "wiz": 600, "guts": 500, "vital": 0,
  "max_speed": 1200, "max_stamina": 1200, "max_power": 1200, "max_wiz": 1200, "max_guts": 1200,
  "motivation": 5, "fans": 250000, "rarity": 3, "race_running_style": 2, "talent_level": 5,
  "turn": 78, "skill_point": 1234, "state": 1, "playing_state": 1, "scenario_id": 4, "route_id": 0,
  "proper_distance_short": 1, "proper_distance_mile": 7, "proper_distance_middle": 8, "proper_distance_long": 5,
  "proper_running_style_nige": 2, "proper_running_style_senko": 8, "proper_running_style_sashi": 7, "proper_running_style_oikomi": 3,
  "proper_ground_turf": 8, "proper_ground_dirt": 1,
  "has_fast_learner": true,
  "chara_effect_discount": 10,
  "skill_tips_rate": [0, 10, 20, 30, 35, 40],
  "skill_array": [{"skill_id": 100061, "level": 3}, {"skill_id": 200012, "level": 1}],
  "disable_skill_id_array": [],
  "skill_tips_array": [{"group_id": 20001, "rarity": 1, "level": 4}],
  "chara_effect_id_array": [7],
  "skill_upgrade_info_array": [{"condition_id": 11, "total_count": 3, "current_count": 1}]
}`

func TestParseCareerSnapshot(t *testing.T) {
	s, err := ParseCareerSnapshot([]byte(careerReadmeExample))
	if err != nil {
		t.Fatal(err)
	}
	if s.SchemaVersion != 1 || s.CardId != 100602 || s.CharaId != 1006 || s.Speed != 1200 || s.Wit != 600 || s.Guts != 500 ||
		s.SkillPoint != 1234 || s.RaceRunningStyle != 2 || s.TalentLevel != 5 || !s.IsFinalScreen || s.ProperDistanceMiddle != 8 ||
		s.ProperRunningStyleSenko != 8 || s.ProperGroundDirt != 1 || s.CapturedAtUnix != 1798718400 {
		t.Fatalf("scalars: %+v", s)
	}
	if !s.HasFastLearner || s.CharaEffectDiscount == nil || *s.CharaEffectDiscount != 10 || s.EffectDiscount() != 10 {
		t.Fatalf("fast learner: %v %v", s.HasFastLearner, s.CharaEffectDiscount)
	}
	if !reflect.DeepEqual(s.SkillArray, []CareerSkill{{100061, 3}, {200012, 1}}) ||
		!reflect.DeepEqual(s.SkillTipsArray, []CareerSkillTip{{20001, 1, 4}}) ||
		!reflect.DeepEqual(s.SkillUpgradeInfoArray, []CareerSkillUpgrade{{11, 3, 1}}) ||
		!reflect.DeepEqual(s.SkillTipsRate, []int{0, 10, 20, 30, 35, 40}) || s.DisableSkillIdArray == nil {
		t.Fatalf("arrays: %+v", s)
	}
}

func TestParseCareerSnapshotNullsAndWrappers(t *testing.T) {
	s, err := ParseCareerSnapshot([]byte(`{"schema_version": 1, "chara_id": null, "card_id": 100602, "speed": null,
		"has_fast_learner": false, "chara_effect_discount": null, "skill_tips_rate": null, "skill_array": null,
		"disable_skill_id_array": null, "skill_tips_array": null, "chara_effect_id_array": [3, 7]}`))
	if err != nil {
		t.Fatal(err)
	}
	if s.CharaId != 1006 || s.Speed != 0 || s.CharaEffectDiscount != nil || s.SkillTipsRate != nil || s.SkillArray != nil {
		t.Fatalf("nulls: %+v", s)
	}
	if !s.HasFastLearner || s.EffectDiscount() != fastLearnerDiscountPercent {
		t.Fatalf("Fast Learner from chara_effect_id_array: %v %d", s.HasFastLearner, s.EffectDiscount())
	}
	zero := 0
	s.CharaEffectDiscount = &zero
	if s.EffectDiscount() != 0 {
		t.Fatal("an explicit discount of 0 must win over Fast Learner")
	}

	for _, raw := range []string{
		`{"chara_info": {"card_id": 101801, "speed": 900, "skill_tips_array": [{"group_id": 20001, "rarity": 1, "level": 2}]}}`,
		`{"data_headers": {}, "data": {"chara_info": {"card_id": 101801, "speed": 900, "skill_tips_array": [{"group_id": 20001, "rarity": 1, "level": 2}]}}}`,
	} {
		s, err := ParseCareerSnapshot([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if s.CardId != 101801 || s.CharaId != 1018 || s.Speed != 900 || len(s.SkillTipsArray) != 1 || s.HasFastLearner {
			t.Fatalf("wrapped chara_info: %+v", s)
		}
	}
	if _, err := ParseCareerSnapshot([]byte(`{"speed": 5}`)); err == nil {
		t.Fatal("a career without a card ID must fail")
	}
	if _, err := ParseCareerSnapshot([]byte(`{`)); err == nil {
		t.Fatal("broken JSON must fail")
	}
}

func TestLoadCareerSnapshotFile(t *testing.T) {
	path := t.TempDir() + "/active_career.json"
	if err := os.WriteFile(path, []byte(careerReadmeExample), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := LoadCareerSnapshot(path)
	if err != nil || s.CardId != 100602 {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err := LoadCareerSnapshot(path + ".missing"); err == nil {
		t.Fatal("a missing file must fail")
	}
	if p, err := DefaultCareerFilePath(); err != nil || !slices.Contains([]string{"active_career.json"}, p[len(p)-len("active_career.json"):]) {
		t.Fatalf("default path %q %v", p, err)
	}
}

func careerDataStore(t *testing.T) *data.DataStore {
	t.Helper()
	ds, err := data.Init()
	if err != nil {
		t.Skipf("master.mdb unavailable: %v", err)
	}
	return ds
}

// findGroup returns the group of an ID, failing the test when there is none
func findGroup(t *testing.T, groups []SkillGroup, groupId int) *SkillGroup {
	t.Helper()
	for i := range groups {
		if groups[i].GroupId == groupId {
			return &groups[i]
		}
	}
	t.Fatalf("no group %d among %d groups", groupId, len(groups))
	return nil
}

func optionIds(g *SkillGroup) []int {
	ids := make([]int, len(g.Options))
	for i, o := range g.Options {
		ids[i] = o.SkillId
	}
	return ids
}

func TestBuildCareerSkillGroups(t *testing.T) {
	ds := careerDataStore(t)
	need := func(id int) int {
		s, ok := ds.PurchasableSkill(id)
		if !ok {
			t.Fatalf("skill %d is not purchasable", id)
		}
		return s.NeedPoints
	}
	cost := func(id, hint int) int { return data.DiscountedSkillPoints(need(id), hint, 10, nil) }
	discount := 10
	s := CareerSnapshot{
		CardId:              100601,
		TalentLevel:         5,
		CharaEffectDiscount: &discount,
		SkillTipsArray: []CareerSkillTip{
			{GroupId: 20001, Rarity: 1, Level: 4},
			{GroupId: 20015, Rarity: 2, Level: 1},
			{GroupId: 20006, Rarity: 1, Level: 2},
			{GroupId: 90006, Rarity: 1, Level: 3},
			{GroupId: 20135, Rarity: 1, Level: 5},
		},
		SkillArray:          []CareerSkill{{SkillId: 100061, Level: 4}, {SkillId: 200062, Level: 1}},
		DisableSkillIdArray: []int{201062},
		ProperDistanceMile:  7, ProperRunningStyleSenko: 7,
	}
	groups := BuildCareerSkillGroups(s, ds)
	if !slices.IsSortedFunc(groups, func(a, b SkillGroup) int { return a.GroupId - b.GroupId }) {
		t.Fatal("groups are not sorted by group ID")
	}
	for _, g := range groups {
		if g.Options[0].Cost != 0 || g.Options[0].GradeDelta != 0 || g.Options[0].Tier != 0 || g.PinnedOption != -1 || g.Excluded {
			t.Fatalf("group %d option 0: %+v", g.GroupId, g)
		}
		for i, o := range g.Options {
			if o.Tier != i || (i > 0 && (o.Cost <= g.Options[i-1].Cost || len(o.Steps) != i || o.Steps[i-1] != o.SkillId)) {
				t.Fatalf("group %d option %d: %+v", g.GroupId, i, o)
			}
		}
	}

	// ○ and ◎ share the white hint; the gold of the group stays closed
	g := findGroup(t, groups, 20001)
	if !reflect.DeepEqual(optionIds(g), []int{0, 200012, 200011}) {
		t.Fatalf("○ ◎ chain: %v", optionIds(g))
	}
	if g.Options[1].Cost != cost(200012, 4) || g.Options[2].Cost != cost(200012, 4)+cost(200011, 4) || g.Options[2].HintLevel != 4 {
		t.Fatalf("○ ◎ costs: %+v", g.Options)
	}
	if g.Options[1].GradeDelta != 129 || g.Options[2].GradeDelta != 174 || g.Options[1].Role != RolePassive {
		t.Fatalf("○ ◎ grades: %+v", g.Options)
	}

	// A gold hint of tier 3 opens ○ and ◎ at hint 0 below it
	g = findGroup(t, groups, 20015)
	if !reflect.DeepEqual(optionIds(g), []int{0, 200152, 200151, 200154}) {
		t.Fatalf("gold chain: %v", optionIds(g))
	}
	if g.Options[3].Cost != cost(200152, 0)+cost(200151, 0)+cost(200154, 1) || g.Options[3].HintLevel != 1 || g.Options[3].Rarity != 2 {
		t.Fatalf("gold chain costs: %+v", g.Options)
	}

	// Owning ○ leaves only ◎ at its own cost
	g = findGroup(t, groups, 20006)
	if g.OwnedSkillId != 200062 || g.Options[0].SkillId != 200062 || !reflect.DeepEqual(optionIds(g), []int{200062, 200061}) {
		t.Fatalf("owned ○: %+v", g)
	}
	if g.Options[1].Cost != cost(200061, 2) || g.Options[1].GradeDelta != 174-129 || !reflect.DeepEqual(g.Options[1].Steps, []int{200061}) {
		t.Fatalf("owned ○ upgrade: %+v", g.Options[1])
	}

	// An inherited unique is a single step
	g = findGroup(t, groups, 90006)
	if !reflect.DeepEqual(optionIds(g), []int{0, 900061}) || g.Options[1].Cost != cost(900061, 3) || g.Options[1].Role != RoleSpeed {
		t.Fatalf("inherited unique: %+v", g)
	}

	// The card's gold 201351 opens its white at the white hint, the gold at hint 0
	g = findGroup(t, groups, 20135)
	if !reflect.DeepEqual(optionIds(g), []int{0, 201352, 201351}) {
		t.Fatalf("innate gold: %v", optionIds(g))
	}
	if g.Options[1].Cost != cost(201352, 5) || g.Options[2].Cost != cost(201352, 5)+cost(201351, 0) || g.Options[2].HintLevel != 0 {
		t.Fatalf("innate gold costs: %+v", g.Options)
	}
	if g.Options[2].GradeDelta != (508*110+50)/100 {
		t.Fatalf("pace gold at A aptitude adds %d", g.Options[2].GradeDelta)
	}

	// Innate whites open at hint 0; a disabled skill closes its group
	g = findGroup(t, groups, 20034)
	if g.Options[1].SkillId != 200342 || g.Options[1].Cost != cost(200342, 0) {
		t.Fatalf("innate white: %+v", g.Options)
	}
	for _, g := range groups {
		for _, o := range g.Options {
			if o.SkillId == 201062 {
				t.Fatalf("disabled skill 201062 offered in group %d", g.GroupId)
			}
		}
	}

	// Without the card's skills only the hinted groups remain
	s.CardId, s.TalentLevel = 0, 0
	if got := len(BuildCareerSkillGroups(s, ds)); got != 5 {
		t.Fatalf("%d groups from hints alone, want 5", got)
	}
}

func TestContestantFromCareer(t *testing.T) {
	ds := careerDataStore(t)
	s, err := ParseCareerSnapshot([]byte(careerReadmeExample))
	if err != nil {
		t.Fatal(err)
	}
	c := ContestantFromCareer(s, ds)
	if c.TrainedCharaId != 0 || c.CardId != 100602 || c.CharaId != 1006 || c.Name == "" || c.RunningStyle != 2 ||
		c.Speed != 1200 || c.Wit != 600 || c.ProperDistance != [4]int{1, 7, 8, 5} || c.ProperRunningStyle != [4]int{2, 8, 7, 3} ||
		c.ProperGround != [2]int{8, 1} || len(c.Skills) != 2 || c.Fans != 250000 || c.TalentLevel != 5 {
		t.Fatalf("contestant: %+v", c)
	}
	if want := ds.FinalGrade(EstimateBaseRankScore(s, ds)); c.FinalGrade != want || c.FinalGrade < 5 {
		t.Fatalf("final grade %d, want %d", c.FinalGrade, want)
	}
	s.RaceRunningStyle = 0
	if got := ContestantFromCareer(s, ds).RunningStyle; got != 2 {
		t.Fatalf("best aptitude style %d, want 2", got)
	}
	s.CharaId = 0
	if got := ContestantFromCareer(s, ds).CharaId; got != 1006 {
		t.Fatalf("chara from card data %d, want 1006", got)
	}
}

// TestEstimateBaseRankScore checks the estimate against the rank scores of the saved veterans
func TestEstimateBaseRankScore(t *testing.T) {
	ds := careerDataStore(t)
	path, err := veteran.DefaultFilePath()
	if err != nil {
		t.Skip(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Skipf("no veterans.json: %v", err)
	}
	defer file.Close()
	vets, err := veteran.Decode(file)
	if err != nil {
		t.Fatal(err)
	}
	n := vets.Len()
	sum, worst, grades := 0.0, 0, 0
	for i := range n {
		v := vets.Get(i)
		s := CareerSnapshot{
			Speed: v.Speed, Stamina: v.Stamina, Power: v.Power, Guts: v.Guts, Wit: v.Wit,
			ProperDistanceShort: v.ProperDistanceShort, ProperDistanceMile: v.ProperDistanceMile,
			ProperDistanceMiddle: v.ProperDistanceMiddle, ProperDistanceLong: v.ProperDistanceLong,
			ProperRunningStyleNige: v.ProperRunningStyleNige, ProperRunningStyleSenko: v.ProperRunningStyleSenko,
			ProperRunningStyleSashi: v.ProperRunningStyleSashi, ProperRunningStyleOikomi: v.ProperRunningStyleOikomi,
		}
		for _, skill := range v.SkillArray {
			s.SkillArray = append(s.SkillArray, CareerSkill{skill.SkillId, skill.Level})
		}
		e := EstimateBaseRankScore(s, ds) - v.RankScore
		sum += float64(e * e)
		worst = max(worst, abs(e))
		if ds.FinalGrade(v.RankScore) == v.Rank {
			grades++
		}
	}
	rmse := math.Sqrt(sum / float64(n))
	t.Logf("%d veterans: rmse %.1f, worst %d, FinalGrade matches the saved rank for %d", n, rmse, worst, grades)
	if n > 20 && (rmse > 60 || worst > 250 || grades != n) {
		t.Fatalf("rmse %.1f worst %d, %d of %d grades match", rmse, worst, grades, n)
	}
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
