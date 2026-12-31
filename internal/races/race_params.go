package races

import "github.com/cicadaclock/umango/internal/veteran"

// RaceStartParams is the starting state of one team trial round
type RaceStartParams struct {
	Round int `json:"round"`
	// race_instance ID in master.mdb, which identifies the course
	RaceInstanceId     int             `json:"race_instance_id"`
	RaceHorseDataArray []RaceHorseData `json:"race_horse_data_array"`
}

// RaceHorseData is one uma entered in a team trial round
type RaceHorseData struct {
	// 1 for the player's team; other values are opponents
	TeamId int `json:"team_id"`
	// Veteran ID, unique within its owner's account
	TrainedCharaId int `json:"trained_chara_id"`
	// Card ID, which identifies the chara and outfit
	CardId int `json:"card_id"`
	// Gate number, counted from 1
	FrameOrder   int             `json:"frame_order"`
	SkillArray   []veteran.Skill `json:"skill_array"`
	RunningStyle RunStyle        `json:"running_style"`

	// Chara ID, which identifies the chara without the outfit
	CharaId     int `json:"chara_id"`
	Speed       int `json:"speed"`
	Stamina     int `json:"stamina"`
	Power       int `json:"pow"`
	Guts        int `json:"guts"`
	Wit         int `json:"wiz"`
	Rarity      int `json:"rarity"`
	TalentLevel int `json:"talent_level"`
	FinalGrade  int `json:"final_grade"`
	Fans        int `json:"fan_count"`
	Wins        int `json:"single_mode_win_count"`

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
}

// GetMyUmas returns the umas of the player's team in the round
func (rsp RaceStartParams) GetMyUmas() []RaceHorseData {
	umas := make([]RaceHorseData, 0, 3)
	for _, rhd := range rsp.RaceHorseDataArray {
		if rhd.ThatsMyUma() {
			umas = append(umas, rhd)
		}
	}
	return umas
}

// ThatsMyUma reports whether the uma belongs to the player's team
func (rhd RaceHorseData) ThatsMyUma() bool {
	return rhd.TeamId == 1
}
