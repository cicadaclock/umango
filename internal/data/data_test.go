package data

import (
	"reflect"
	"testing"
)

// setup loads master.mdb from the local game install, which these tests require
func setup(t *testing.T) *DataStore {
	dataStore, err := Init()
	if err != nil {
		t.Errorf("init dataStore: %v", err)
	}
	return dataStore
}

// TestFactorNames checks the names of stat, aptitude, race, skill and unique skill factors
func TestFactorNames(t *testing.T) {
	dataStore := setup(t)

	factorIds := []int{
		303,
		3202,
		1000401,
		1001101,
		2003501,
		2004901,
		2010503,
		2011601,
		2015603,
	}
	want := []string{
		"Power",
		"Mile",
		"Oka Sho",
		"Yasuda Kinen",
		"Corner Recovery ○",
		"Nimble Navigator",
		"Shifting Gears",
		"Murmur",
		"Lucky Seven",
	}
	result := dataStore.FactorNames(factorIds)
	if !reflect.DeepEqual(result, want) {
		t.Errorf("factor ids: %v\nGot: %v\nWant: %v", factorIds, result, want)
	}
}

// TestMapVeteranCardIdToCharaId checks the chara ID of a card ID
func TestMapVeteranCardIdToCharaId(t *testing.T) {
	dataStore := setup(t)

	veteranCardId := []int{101801}
	result := dataStore.VeteranCardChara(veteranCardId)
	want := []int{1018}
	if !reflect.DeepEqual(result, want) {
		t.Errorf("MapVeteranCardIdToCharaName(%d) == \"%d\", want: %d", veteranCardId, result, want)
	}
}

// TestMapVeteranCardIdToCharaName checks the chara name of a card ID
func TestMapVeteranCardIdToCharaName(t *testing.T) {
	dataStore := setup(t)

	veteranCardId := []int{101801}
	result := dataStore.VeteranCardCharaName(veteranCardId)
	want := []string{"Air Groove"}
	if !reflect.DeepEqual(result, want) {
		t.Errorf("MapVeteranCardIdToCharaName(%d) == \"%s\", want: %s", veteranCardId, result, want)
	}
}

// TestMapVeteranCardIdToCharaTitle checks the title and name of a card ID
func TestMapVeteranCardIdToCharaTitle(t *testing.T) {
	dataStore := setup(t)

	veteranCardId := []int{101801}
	result := dataStore.VeteranCardCharaTitle(veteranCardId)
	want := []string{"[Empress Road] Air Groove"}
	if !reflect.DeepEqual(result, want) {
		t.Errorf("MapVeteranCardIdToCharaName(%d) == \"%s\", want: %s", veteranCardId, result, want)
	}
}

// TestPurchasableSkills checks the tiers of a ○ ◎ gold group, an inherited unique, and that
// negative skills and uniques are left out
func TestPurchasableSkills(t *testing.T) {
	dataStore := setup(t)

	group := dataStore.PurchasableSkillsByGroup(20001)
	var ids, rates []int
	for _, s := range group {
		ids = append(ids, s.Id)
		rates = append(rates, s.GroupRate)
	}
	if !reflect.DeepEqual(ids, []int{200012, 200011, 200014}) || !reflect.DeepEqual(rates, []int{1, 2, 3}) {
		t.Fatalf("group 20001: ids %v rates %v", ids, rates)
	}
	if group[0].NeedPoints != 90 || group[0].GradeValue != 129 || group[0].Rarity != 1 || group[2].Rarity != 2 {
		t.Fatalf("Right-Handed ○: %+v, gold %+v", group[0], group[2])
	}
	if s, ok := dataStore.PurchasableSkill(900061); !ok || s.Rarity != 1 || s.GroupRate != 2 || s.NeedPoints != 200 || s.AbilityType1 != 27 {
		t.Fatalf("inherited unique 900061: %+v %v", s, ok)
	}
	for _, id := range []int{200013, 100061, 202141} {
		if _, ok := dataStore.PurchasableSkill(id); ok {
			t.Fatalf("skill %d should not be purchasable", id)
		}
	}
	if got := len(dataStore.PurchasableSkillsByGroup(-5)); got != 0 {
		t.Fatalf("unknown group holds %d skills", got)
	}
	if g := dataStore.SkillGrade(100141); g.Value != 340 || g.Rarity != 4 {
		t.Fatalf("unique 100141 grade %+v", g)
	}
	if g := dataStore.SkillGrade(201351); g.RunningStyle != 2 || g.DistanceType != 0 || dataStore.SkillGradeValue(201351) != 508 {
		t.Fatalf("pace skill 201351 grade %+v", g)
	}
}

// TestAvailableSkillSets checks the skills that a card offers at each talent level
func TestAvailableSkillSets(t *testing.T) {
	dataStore := setup(t)

	if got := dataStore.CardInnateSkills(100601, 1); !reflect.DeepEqual(got, []int{200342, 201062, 201352}) {
		t.Fatalf("talent 1: %v", got)
	}
	if got := dataStore.CardInnateSkills(100601, 3); !reflect.DeepEqual(got, []int{200342, 201062, 201352, 200222, 201351}) {
		t.Fatalf("talent 3: %v", got)
	}
	if got := dataStore.CardInnateSkills(100601, 5); len(got) != 7 {
		t.Fatalf("talent 5: %v", got)
	}
	if got := dataStore.CardInnateSkills(1, 5); got != nil {
		t.Fatalf("unknown card: %v", got)
	}
}

// TestFinalGrade checks the band edges of single_mode_rank and clamping outside them
func TestFinalGrade(t *testing.T) {
	dataStore := setup(t)

	for score, want := range map[int]int{-50: 1, 0: 1, 299: 1, 300: 2, 12099: 13, 12100: 14, 19599: 18, 71400: 98, 99999: 98, 250000: 98} {
		if got := dataStore.FinalGrade(score); got != want {
			t.Errorf("FinalGrade(%d) = %d, want %d", score, got, want)
		}
	}
}

// TestDiscountedSkillPoints checks every hint level with and without Fast Learner, a custom rate
// table and clamping
func TestDiscountedSkillPoints(t *testing.T) {
	plain := []int{180, 162, 144, 126, 117, 108}
	fastLearner := []int{162, 144, 126, 108, 99, 90}
	for level := range 6 {
		if got := DiscountedSkillPoints(180, level, 0, nil); got != plain[level] {
			t.Errorf("hint %d: %d, want %d", level, got, plain[level])
		}
		if got := DiscountedSkillPoints(180, level, 10, []int{0, 10, 20, 30, 35, 40}); got != fastLearner[level] {
			t.Errorf("hint %d with Fast Learner: %d, want %d", level, got, fastLearner[level])
		}
	}
	if got := DiscountedSkillPoints(130, 3, 10, nil); got != 78 {
		t.Errorf("130 at hint 3 with Fast Learner: %d, want 78", got)
	}
	if got := DiscountedSkillPoints(110, 9, 0, nil); got != 66 {
		t.Errorf("hint clamped to 5: %d, want 66", got)
	}
	if got := DiscountedSkillPoints(110, -1, 0, nil); got != 110 {
		t.Errorf("hint clamped to 0: %d, want 110", got)
	}
	if got := DiscountedSkillPoints(200, 1, 0, []int{0, 50}); got != 100 {
		t.Errorf("custom rate table: %d, want 100", got)
	}
	if got := DiscountedSkillPoints(200, 5, 70, nil); got != 0 {
		t.Errorf("discount above 100%%: %d, want 0", got)
	}
}
