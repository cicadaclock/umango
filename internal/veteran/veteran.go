// Package veteran reads veterans.json files and calculates legacy affinity.
package veteran

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/ichiban/soa"
)

// Veteran is one trained uma in a veterans.json file
//go:generate go tool soagen
type Veteran struct {
	// Veteran ID, unique within the player's account
	LocalVeteranId int `json:"trained_chara_id"`
	// Card ID, which identifies the chara and outfit
	CardId     int    `json:"card_id"`
	CreateTime string `json:"create_time"`
	RankScore  int    `json:"rank_score"`
	// Factor IDs of the veteran's own factors
	FactorIdArray []int   `json:"factor_id_array"`
	SkillArray    []Skill `json:"skill_array"`

	Speed   int `json:"speed"`
	Stamina int `json:"stamina"`
	Power   int `json:"power"`
	Guts    int `json:"guts"`
	Wit     int `json:"wiz"`

	Rank        int `json:"rank"`
	Rarity      int `json:"rarity"`
	TalentLevel int `json:"talent_level"`
	// Running style, numbered as in races.RunStyle
	RunningStyle int `json:"running_style"`
	Fans         int `json:"fans"`
	// Races won. Older veterans store 0 here, so Decode counts the first places of their race results.
	Wins     int `json:"wins"`
	IsLocked int `json:"is_locked"`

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

	// Legacy parents and grandparents of the veteran
	SuccessionCharaArray []SuccessionChara `json:"succession_chara_array"`
	// Win saddle IDs in ascending order
	WinSaddleIdArray []int `json:"win_saddle_id_array"`
	// Epithet IDs
	NicknameIdArray []int `json:"nickname_id_array"`
}

// Skill is one skill of an uma and its level
type Skill struct {
	SkillId int `json:"skill_id"`
	Level   int `json:"level"`
}

// SuccessionChara is one legacy parent or grandparent of a veteran
type SuccessionChara struct {
	// Card ID, which identifies the chara and outfit
	CardId int `json:"card_id"`
	// Factor IDs of this member's own factors
	FactorIdArray []int `json:"factor_id_array"`
	// Win saddle IDs in ascending order
	WinSaddleIdArray []int `json:"win_saddle_id_array"`
	// Position in the legacy tree; 10 and 20 are the veteran's two parents
	PositionId int `json:"position_id"`
}

// DefaultFilePath returns the path of the veterans.json that the player exports
func DefaultFilePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find home folder: %w", err)
	}
	return filepath.Join(home, "Documents", "Saved races", "veterans.json"), nil
}

// AptitudeLetter returns the letter of an aptitude grade from 1 (G) to 8 (S), or "-" for any other
func AptitudeLetter(grade int) string {
	if grade < 1 || grade > 8 {
		return "-"
	}
	return "GFEDCBAS"[grade-1 : grade]
}

// BestTTCategory returns the team trial category that suits the veteran best, numbered as
// races.DistanceType: 1 Sprint, 2 Mile, 3 Medium, 4 Long, 5 Dirt. A veteran with a strong dirt
// aptitude, at least as high as turf, counts as Dirt. Otherwise the best distance aptitude wins,
// and ties go to Mile, then Medium, Sprint and Long.
func (v Veteran) BestTTCategory() int {
	if v.ProperGroundDirt >= 7 && v.ProperGroundDirt >= v.ProperGroundTurf {
		return 5
	}
	best := 2
	for _, category := range [...]int{3, 1, 4} {
		if v.DistanceAptitude(category) > v.DistanceAptitude(best) {
			best = category
		}
	}
	return best
}

// GroundAptitude returns the aptitude for dirt or turf
func (v Veteran) GroundAptitude(isDirt bool) int {
	if isDirt {
		return v.ProperGroundDirt
	}
	return v.ProperGroundTurf
}

// DistanceAptitude returns the aptitude for a team trial category, numbered as races.DistanceType.
// Dirt rounds run at several distances, so the best distance aptitude stands for them.
func (v Veteran) DistanceAptitude(category int) int {
	switch category {
	case 1:
		return v.ProperDistanceShort
	case 2:
		return v.ProperDistanceMile
	case 3:
		return v.ProperDistanceMiddle
	case 4:
		return v.ProperDistanceLong
	}
	return max(v.ProperDistanceShort, v.ProperDistanceMile, v.ProperDistanceMiddle, v.ProperDistanceLong)
}

// StyleAptitude returns the aptitude for a running style, numbered as races.RunStyle, or 0 for any other
func (v Veteran) StyleAptitude(style int) int {
	switch style {
	case 1:
		return v.ProperRunningStyleNige
	case 2:
		return v.ProperRunningStyleSenko
	case 3:
		return v.ProperRunningStyleSashi
	case 4:
		return v.ProperRunningStyleOikomi
	}
	return 0
}

// Decode reads a veterans.json document into a VeteranSlice. A veteran whose stored win count is 0
// gets the first places of its race results instead.
func Decode(r io.Reader) (*VeteranSlice, error) {
	// An unnamed type keeps the SoA generator from reading it as a veteran of its own
	var decoded []struct {
		Veteran
		RaceResultList []struct {
			ResultRank int `json:"result_rank"`
		} `json:"race_result_list"`
	}
	if err := json.NewDecoder(r).Decode(&decoded); err != nil {
		return nil, fmt.Errorf("decode veteran list: %w", err)
	}
	veteranSlice := soa.Make[VeteranSlice](0, len(decoded))
	for i := range decoded {
		veteran := &decoded[i]
		if veteran.Wins == 0 {
			for _, result := range veteran.RaceResultList {
				if result.ResultRank == 1 {
					veteran.Wins++
				}
			}
		}
		veteranSlice = soa.Append(veteranSlice, veteran.Veteran)
	}
	return &veteranSlice, nil
}
