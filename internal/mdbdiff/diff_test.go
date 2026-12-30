package mdbdiff

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestDiffFilesTablesAndCampaigns(t *testing.T) {
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "old.mdb")
	newPath := filepath.Join(dir, "new.mdb")

	createTestDB(t, oldPath, []string{
		`CREATE TABLE single_pk (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE text_data (id INTEGER NOT NULL, category INTEGER NOT NULL, "index" INTEGER NOT NULL, text TEXT NOT NULL, PRIMARY KEY(category, "index"))`,
		`CREATE TABLE keyless_tbl (grp INTEGER NOT NULL, val TEXT NOT NULL)`,
		`CREATE TABLE dropped_tbl (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE empty_dropped_tbl (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE campaign_data (campaign_id INTEGER PRIMARY KEY, effect_type_1 INTEGER NOT NULL, effect_value_1 INTEGER NOT NULL, start_time INTEGER NOT NULL, end_time INTEGER NOT NULL)`,
	}, []string{
		`INSERT INTO single_pk VALUES (1, 'unchanged'), (2, 'old_name'), (3, 'to_delete')`,
		`INSERT INTO text_data VALUES
			(187, 187, 10, 'Old Campaign'),
			(188, 188, 10, 'Old Desc'),
			(187, 187, 20, 'Deleted Campaign'),
			(188, 188, 20, 'Deleted Desc'),
			(187, 187, 30, 'Hidden Campaign'),
			(188, 188, 30, 'Hidden Desc')`,
		`INSERT INTO keyless_tbl VALUES (1, 'a'), (1, 'b'), (2, 'c')`,
		`INSERT INTO dropped_tbl VALUES (100), (200)`,
		`INSERT INTO campaign_data VALUES
			(10, 2, 3, 1700000000, 1700500000),
			(20, 5, 1, 1699000000, 1699500000),
			(30, 0, 0, 1700000000, 1700500000)`,
	})

	createTestDB(t, newPath, []string{
		`CREATE TABLE single_pk (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE text_data (id INTEGER NOT NULL, category INTEGER NOT NULL, "index" INTEGER NOT NULL, text TEXT NOT NULL, PRIMARY KEY(category, "index"))`,
		`CREATE TABLE keyless_tbl (grp INTEGER NOT NULL, val TEXT NOT NULL)`,
		`CREATE TABLE added_tbl (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE empty_added_tbl (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE campaign_data (campaign_id INTEGER PRIMARY KEY, effect_type_1 INTEGER NOT NULL, effect_value_1 INTEGER NOT NULL, start_time INTEGER NOT NULL, end_time INTEGER NOT NULL)`,
	}, []string{
		`INSERT INTO single_pk VALUES (1, 'unchanged'), (2, 'new_name'), (4, 'added')`,
		`INSERT INTO text_data VALUES
			(187, 187, 10, 'Old Campaign'),
			(188, 188, 10, 'Old Desc'),
			(187, 187, 30, 'Hidden Campaign'),
			(188, 188, 30, 'Hidden Desc'),
			(187, 187, 40, 'New Campaign'),
			(188, 188, 40, 'New Desc')`,
		// Reordered identical rows plus one added and one deleted.
		`INSERT INTO keyless_tbl VALUES (1, 'b'), (1, 'a'), (3, 'd')`,
		`INSERT INTO added_tbl VALUES (1)`,
		// Campaign 10 changed end_time; 20 deleted; 30 changed (effect_type_1=0, should count in TableDiff only); 40 added; 50 added with effect_type_1=0 (should count in TableDiff only).
		`INSERT INTO campaign_data VALUES
			(10, 2, 3, 1700000000, 1700600000),
			(30, 0, 99, 1700000000, 1700500000),
			(40, 1, 200, 1701000000, 1701500000),
			(50, 0, 0, 1701000000, 1701500000)`,
	})

	res, err := DiffFiles(oldPath, newPath)
	if err != nil {
		t.Fatalf("DiffFiles() error = %v", err)
	}

	gotTables := make(map[string]TableDiff)
	for _, td := range res.Tables {
		gotTables[td.Table] = td
	}

	wantTables := map[string]TableDiff{
		"added_tbl":         {Table: "added_tbl", Status: TableAdded, Added: 1},
		"campaign_data":     {Table: "campaign_data", Status: TableChanged, Added: 2, Deleted: 1, Changed: 2},
		"dropped_tbl":       {Table: "dropped_tbl", Status: TableRemoved, Deleted: 2},
		"empty_added_tbl":   {Table: "empty_added_tbl", Status: TableAdded, Added: 0},
		"empty_dropped_tbl": {Table: "empty_dropped_tbl", Status: TableRemoved, Deleted: 0},
		"keyless_tbl":       {Table: "keyless_tbl", Status: TableChanged, Added: 1, Deleted: 1},
		"single_pk":         {Table: "single_pk", Status: TableChanged, Added: 1, Deleted: 1, Changed: 1},
		"text_data":         {Table: "text_data", Status: TableChanged, Added: 2, Deleted: 2},
	}
	if len(gotTables) != len(wantTables) {
		t.Fatalf("diff tables count = %d (%+v), want %d (%+v)", len(gotTables), gotTables, len(wantTables), wantTables)
	}
	for name, want := range wantTables {
		if gotTables[name] != want {
			t.Errorf("table %q = %+v, want %+v", name, gotTables[name], want)
		}
	}

	// Verify campaign_data detail diff filters out effect_type_1 = 0 (IDs 30 and 50).
	if len(res.Campaign.Added) != 1 || res.Campaign.Added[0].CampaignID != 40 {
		t.Fatalf("Campaign.Added = %+v, want single ID 40", res.Campaign.Added)
	}
	if res.Campaign.Added[0].Title != "New Campaign" || res.Campaign.Added[0].Description != "New Desc" {
		t.Errorf("Added campaign text = (%q, %q)", res.Campaign.Added[0].Title, res.Campaign.Added[0].Description)
	}
	if !res.Campaign.Added[0].StartTime.Equal(time.Unix(1701000000, 0).UTC()) {
		t.Errorf("Added StartTime = %v", res.Campaign.Added[0].StartTime)
	}

	if len(res.Campaign.Deleted) != 1 || res.Campaign.Deleted[0].CampaignID != 20 {
		t.Fatalf("Campaign.Deleted = %+v, want single ID 20", res.Campaign.Deleted)
	}
	if res.Campaign.Deleted[0].Title != "Deleted Campaign" || res.Campaign.Deleted[0].Description != "Deleted Desc" {
		t.Errorf("Deleted campaign text = (%q, %q)", res.Campaign.Deleted[0].Title, res.Campaign.Deleted[0].Description)
	}

	if len(res.Campaign.Changed) != 1 || res.Campaign.Changed[0].New.CampaignID != 10 {
		t.Fatalf("Campaign.Changed = %+v, want single ID 10", res.Campaign.Changed)
	}
	if res.Campaign.Changed[0].Old.EndTime.Unix() != 1700500000 || res.Campaign.Changed[0].New.EndTime.Unix() != 1700600000 {
		t.Errorf("Changed EndTime = %v -> %v", res.Campaign.Changed[0].Old.EndTime, res.Campaign.Changed[0].New.EndTime)
	}
}

func TestDiffFilesIdenticalShortCircuits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "same.mdb")
	createTestDB(t, path, []string{`CREATE TABLE t (id INTEGER PRIMARY KEY)`}, []string{`INSERT INTO t VALUES (1)`})

	res, err := DiffFiles(path, path)
	if err != nil {
		t.Fatalf("DiffFiles() error = %v", err)
	}
	if res.HasTableChanges() || !res.Campaign.IsEmpty() || !res.Announce.IsEmpty() || !res.Scenario.IsEmpty() || !res.Champions.IsEmpty() || !res.StoryEvent.IsEmpty() {
		t.Fatalf("expected empty diff for identical files, got %+v", res)
	}
}

func TestDiffScenarioAndChampionsSchedule(t *testing.T) {
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "old.mdb")
	newPath := filepath.Join(dir, "new.mdb")

	schema := []string{
		`CREATE TABLE text_data (id INTEGER NOT NULL, category INTEGER NOT NULL, "index" INTEGER NOT NULL, text TEXT NOT NULL, PRIMARY KEY(category, "index"))`,
		`CREATE TABLE single_mode_scenario (id INTEGER PRIMARY KEY, start_date INTEGER NOT NULL, end_date INTEGER NOT NULL, max_speed INTEGER NOT NULL, max_stamina INTEGER NOT NULL, max_pow INTEGER NOT NULL, max_guts INTEGER NOT NULL, max_wiz INTEGER NOT NULL)`,
		`CREATE TABLE champions_schedule (id INTEGER PRIMARY KEY, resource_id INTEGER NOT NULL, start_date INTEGER NOT NULL, end_date INTEGER NOT NULL)`,
		`CREATE TABLE champions_race_condition (champions_id INTEGER NOT NULL, round_id INTEGER NOT NULL, race_instance_id INTEGER NOT NULL, race_condition_id INTEGER NOT NULL, PRIMARY KEY(champions_id, round_id))`,
		`CREATE TABLE race_instance (id INTEGER PRIMARY KEY, race_id INTEGER NOT NULL)`,
		`CREATE TABLE race (id INTEGER PRIMARY KEY, course_set INTEGER NOT NULL)`,
		`CREATE TABLE race_course_set (id INTEGER PRIMARY KEY, race_track_id INTEGER NOT NULL, distance INTEGER NOT NULL, ground INTEGER NOT NULL)`,
	}

	createTestDB(t, oldPath, schema, []string{
		`INSERT INTO text_data VALUES
			(119, 119, 1, 'URA Finale'),
			(119, 119, 2, 'Unity Cup'),
			(206, 206, 21, 'Capricorn Cup'),
			(206, 206, 22, 'Aquarius Cup'),
			(35, 35, 10006, 'Tokyo'),
			(35, 35, 10007, 'Chukyo')`,
		`INSERT INTO single_mode_scenario VALUES
			(1, 1700000000, 1800000000, 200, 200, 200, 200, 200),
			(2, 1710000000, 1800000000, 100, 100, 100, 100, 600)`,
		`INSERT INTO champions_schedule VALUES
			(21, 1, 1793138400, 1794002399),
			(22, 2, 1794952800, 1795816799)`,
		`INSERT INTO champions_race_condition VALUES (21, 0, 1, 1), (22, 0, 2, 1)`,
		`INSERT INTO race_instance VALUES (1, 101), (2, 102)`,
		`INSERT INTO race VALUES (101, 201), (102, 202)`,
		`INSERT INTO race_course_set VALUES (201, 10007, 1200, 1), (202, 10006, 1600, 2)`,
	})

	createTestDB(t, newPath, schema, []string{
		`INSERT INTO text_data VALUES
			(119, 119, 1, 'URA Finale'),
			(119, 119, 5, 'Grandmasters' || char(10) || 'Legacies Immortal'),
			(206, 206, 21, 'Capricorn Cup'),
			(206, 206, 23, 'Pisces Cup'),
			(35, 35, 10006, 'Tokyo'),
			(35, 35, 10007, 'Chukyo'),
			(35, 35, 10009, 'Hanshin')`,
		`INSERT INTO single_mode_scenario VALUES
			(1, 1700000000, 1850000000, 200, 200, 200, 200, 200),
			(5, 1795000000, 2524608000, 300, 300, 300, 300, 400)`,
		`INSERT INTO champions_schedule VALUES
			(21, 1, 1793138400, 1794090000),
			(23, 3, 1796500000, 1797300000)`,
		`INSERT INTO champions_race_condition VALUES (21, 0, 1, 1), (23, 0, 3, 1)`,
		`INSERT INTO race_instance VALUES (1, 101), (3, 103)`,
		`INSERT INTO race VALUES (101, 201), (103, 203)`,
		`INSERT INTO race_course_set VALUES (201, 10007, 1200, 1), (203, 10009, 2000, 1)`,
	})

	res, err := DiffFiles(oldPath, newPath)
	if err != nil {
		t.Fatalf("DiffFiles() error = %v", err)
	}

	if len(res.Scenario.Added) != 1 || res.Scenario.Added[0].ID != 5 || res.Scenario.Added[0].Title != "Grandmasters Legacies Immortal" {
		t.Fatalf("unexpected Scenario.Added: %+v", res.Scenario.Added)
	}
	if len(res.Scenario.Deleted) != 1 || res.Scenario.Deleted[0].ID != 2 || res.Scenario.Deleted[0].Title != "Unity Cup" {
		t.Fatalf("unexpected Scenario.Deleted: %+v", res.Scenario.Deleted)
	}
	if len(res.Scenario.Changed) != 1 || res.Scenario.Changed[0].New.EndTime.Unix() != 1850000000 {
		t.Fatalf("unexpected Scenario.Changed: %+v", res.Scenario.Changed)
	}

	if len(res.Champions.Added) != 1 || res.Champions.Added[0].ID != 23 || res.Champions.Added[0].Title != "Pisces Cup" || res.Champions.Added[0].Course != "Hanshin Turf 2000m" {
		t.Fatalf("unexpected Champions.Added: %+v", res.Champions.Added)
	}
	if len(res.Champions.Deleted) != 1 || res.Champions.Deleted[0].ID != 22 || res.Champions.Deleted[0].Title != "Aquarius Cup" || res.Champions.Deleted[0].Course != "Tokyo Dirt 1600m" {
		t.Fatalf("unexpected Champions.Deleted: %+v", res.Champions.Deleted)
	}
	if len(res.Champions.Changed) != 1 || res.Champions.Changed[0].New.ID != 21 || res.Champions.Changed[0].New.Course != "Chukyo Turf 1200m" {
		t.Fatalf("unexpected Champions.Changed: %+v", res.Champions.Changed)
	}
}

func TestDiffAnnounceData(t *testing.T) {
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "old.mdb")
	newPath := filepath.Join(dir, "new.mdb")

	schema := []string{
		`CREATE TABLE text_data (id INTEGER NOT NULL, category INTEGER NOT NULL, "index" INTEGER NOT NULL, text TEXT NOT NULL, PRIMARY KEY(category, "index"))`,
		`CREATE TABLE announce_data (id INTEGER PRIMARY KEY, announce_type INTEGER NOT NULL, announce_id INTEGER NOT NULL, priority INTEGER NOT NULL, start_date INTEGER NOT NULL, end_date INTEGER NOT NULL)`,
		`CREATE TABLE announce_character (id INTEGER PRIMARY KEY, movie_id INTEGER NOT NULL, can_end_second INTEGER NOT NULL)`,
		`CREATE TABLE announce_support_card (id INTEGER PRIMARY KEY, type INTEGER NOT NULL, cuts_pattern INTEGER NOT NULL, support_card_id_a INTEGER NOT NULL, support_card_id_b INTEGER NOT NULL, support_card_id_c INTEGER NOT NULL)`,
		`CREATE TABLE gacha_available (gacha_id INTEGER NOT NULL, card_id INTEGER NOT NULL, card_type INTEGER NOT NULL, rarity INTEGER NOT NULL, odds INTEGER NOT NULL, is_pickup INTEGER NOT NULL, recommend_order INTEGER NOT NULL, is_prize_selectable INTEGER NOT NULL, PRIMARY KEY(gacha_id, card_id))`,
	}

	createTestDB(t, oldPath, schema, []string{
		`INSERT INTO text_data VALUES
			(4, 4, 101501, '[O Sole Suo!] T.M. Opera O'),
			(75, 75, 30024, '[Get Lots of Hugs for Me] Oguri Cap'),
			(75, 75, 20023, '[Lamplit Training of a Witch-to-Be] Sweep Tosho')`,
		`INSERT INTO announce_character VALUES (101, 30004, 6000)`,
		`INSERT INTO announce_support_card VALUES (501, 1, 2, 30024, 20023, 0)`,
		`INSERT INTO gacha_available VALUES (30004, 101501, 1, 3, 75000, 1, 1, 0)`,
		`INSERT INTO announce_data VALUES
			(30004, 1, 101, 1, 1750897800, 1751493599),
			(30005, 2, 501, 1, 1750897800, 1751493599)`,
	})

	createTestDB(t, newPath, schema, []string{
		`INSERT INTO text_data VALUES
			(4, 4, 101501, '[O Sole Suo!] T.M. Opera O'),
			(4, 4, 100302, '[Beyond the Horizon] Tokai Teio'),
			(4, 4, 101302, '[End of the Skies] Mejiro McQueen'),
			(75, 75, 30028, '[Fire at My Heels] Kitasan Black'),
			(75, 75, 30029, '[The Will to Overtake] Satono Diamond')`,
		`INSERT INTO announce_character VALUES (101, 30004, 6000), (104, 30010, 11800)`,
		`INSERT INTO announce_support_card VALUES (504, 3, 2, 30028, 30029, 0)`,
		`INSERT INTO gacha_available VALUES
			(30004, 101501, 1, 3, 75000, 1, 1, 0),
			(30010, 101302, 1, 3, 75000, 1, 2, 0),
			(30010, 100302, 1, 3, 75000, 1, 1, 0),
			(30010, 100101, 1, 3, 10000, 0, 0, 0)`,
		`INSERT INTO announce_data VALUES
			(30004, 1, 101, 1, 1750897800, 1751580000),
			(30010, 1, 104, 1, 1752703200, 1754085599),
			(30011, 2, 504, 1, 1752703200, 1754085599)`,
	})

	res, err := DiffFiles(oldPath, newPath)
	if err != nil {
		t.Fatalf("DiffFiles() error = %v", err)
	}

	if len(res.Announce.Added) != 2 {
		t.Fatalf("Announce.Added count = %d (%+v), want 2", len(res.Announce.Added), res.Announce.Added)
	}
	if res.Announce.Added[0].ID != 30010 || res.Announce.Added[0].AnnounceType != AnnounceTypeCharacter ||
		res.Announce.Added[0].Title != "[Beyond the Horizon] Tokai Teio, [End of the Skies] Mejiro McQueen" {
		t.Errorf("unexpected added character announce: %+v", res.Announce.Added[0])
	}
	if res.Announce.Added[1].ID != 30011 || res.Announce.Added[1].AnnounceType != AnnounceTypeSupportCard ||
		res.Announce.Added[1].Title != "[Fire at My Heels] Kitasan Black, [The Will to Overtake] Satono Diamond" {
		t.Errorf("unexpected added support announce: %+v", res.Announce.Added[1])
	}

	if len(res.Announce.Deleted) != 1 || res.Announce.Deleted[0].ID != 30005 ||
		res.Announce.Deleted[0].Title != "[Get Lots of Hugs for Me] Oguri Cap, [Lamplit Training of a Witch-to-Be] Sweep Tosho" {
		t.Errorf("unexpected deleted announce: %+v", res.Announce.Deleted)
	}

	if len(res.Announce.Changed) != 1 || res.Announce.Changed[0].New.ID != 30004 ||
		res.Announce.Changed[0].New.Title != "[O Sole Suo!] T.M. Opera O" ||
		res.Announce.Changed[0].New.EndTime.Unix() != 1751580000 {
		t.Errorf("unexpected changed announce: %+v", res.Announce.Changed)
	}
}

func TestDiffStoryEventData(t *testing.T) {
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "old.mdb")
	newPath := filepath.Join(dir, "new.mdb")

	schema := []string{
		`CREATE TABLE text_data (id INTEGER NOT NULL, category INTEGER NOT NULL, "index" INTEGER NOT NULL, text TEXT NOT NULL, PRIMARY KEY(category, "index"))`,
		`CREATE TABLE story_event_data (story_event_id INTEGER PRIMARY KEY, announce_id INTEGER NOT NULL, consume_tp_ratio INTEGER NOT NULL, bonus_reward_ratio INTEGER NOT NULL, notice_date INTEGER NOT NULL, start_date INTEGER NOT NULL, middle_date_01 INTEGER NOT NULL, middle_date_02 INTEGER NOT NULL, ending_date INTEGER NOT NULL, end_date INTEGER NOT NULL)`,
	}

	createTestDB(t, oldPath, schema, []string{
		`INSERT INTO text_data VALUES
			(189, 189, 1020, 'Illuminate the Heart'),
			(189, 189, 1021, 'Old Deleted Story')`,
		`INSERT INTO story_event_data VALUES
			(1020, 10, 100, 100, 1790287200, 1790632800, 1791000000, 1791400000, 1791842399, 1792101599),
			(1021, 11, 100, 100, 1792188000, 1792533600, 1792800000, 1793200000, 1793570399, 1793829599)`,
	})

	createTestDB(t, newPath, schema, []string{
		`INSERT INTO text_data VALUES
			(189, 189, 1020, 'Illuminate the Heart'),
			(189, 189, 1023, 'Leap into a New World!')`,
		`INSERT INTO story_event_data VALUES
			(1020, 10, 100, 100, 1790287200, 1790632800, 1791000000, 1791400000, 1791842399, 1792200000),
			(1023, 13, 100, 100, 1795816800, 1796162400, 1796500000, 1796900000, 1797371999, 1797631199)`,
	})

	res, err := DiffFiles(oldPath, newPath)
	if err != nil {
		t.Fatalf("DiffFiles() error = %v", err)
	}
	if len(res.StoryEvent.Added) != 1 || res.StoryEvent.Added[0].ID != 1023 || res.StoryEvent.Added[0].Title != "Leap into a New World!" {
		t.Fatalf("unexpected StoryEvent.Added: %+v", res.StoryEvent.Added)
	}
	if len(res.StoryEvent.Deleted) != 1 || res.StoryEvent.Deleted[0].ID != 1021 || res.StoryEvent.Deleted[0].Title != "Old Deleted Story" {
		t.Fatalf("unexpected StoryEvent.Deleted: %+v", res.StoryEvent.Deleted)
	}
	if len(res.StoryEvent.Changed) != 1 || res.StoryEvent.Changed[0].New.ID != 1020 || res.StoryEvent.Changed[0].New.EndTime.Unix() != 1792200000 {
		t.Fatalf("unexpected StoryEvent.Changed: %+v", res.StoryEvent.Changed)
	}
}

func TestLoadChampionsRoundMilestonesAfter(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "master.mdb")

	schema := []string{
		`CREATE TABLE text_data (id INTEGER NOT NULL, category INTEGER NOT NULL, "index" INTEGER NOT NULL, text TEXT NOT NULL, PRIMARY KEY(category, "index"))`,
		`CREATE TABLE champions_race_condition (champions_id INTEGER NOT NULL, round_id INTEGER NOT NULL, race_instance_id INTEGER NOT NULL, race_condition_id INTEGER NOT NULL, PRIMARY KEY(champions_id, round_id))`,
		`CREATE TABLE race_instance (id INTEGER PRIMARY KEY, race_id INTEGER NOT NULL)`,
		`CREATE TABLE race (id INTEGER PRIMARY KEY, course_set INTEGER NOT NULL)`,
		`CREATE TABLE race_course_set (id INTEGER PRIMARY KEY, race_track_id INTEGER NOT NULL, distance INTEGER NOT NULL, ground INTEGER NOT NULL)`,
		`CREATE TABLE champions_round_schedule (id INTEGER PRIMARY KEY, champions_id INTEGER NOT NULL, round INTEGER NOT NULL, round_detail INTEGER NOT NULL, start_date INTEGER NOT NULL, end_date INTEGER NOT NULL, interval_start_time INTEGER NOT NULL, interval_end_time INTEGER NOT NULL)`,
	}

	createTestDB(t, dbPath, schema, []string{
		`INSERT INTO text_data VALUES (206, 206, 23, 'Pisces Cup'), (35, 35, 10009, 'Hanshin')`,
		`INSERT INTO champions_race_condition VALUES (23, 0, 1, 1)`,
		`INSERT INTO race_instance VALUES (1, 101)`,
		`INSERT INTO race VALUES (101, 201)`,
		`INSERT INTO race_course_set VALUES (201, 10009, 2000, 1)`,
		`INSERT INTO champions_round_schedule VALUES
			(1, 23, 0, 0, 1700000000, 1700100000, 0, 0),
			(2, 23, 1, 0, 1700100000, 1700200000, 0, 0),
			(3, 23, 2, 0, 1700200000, 1700300000, 0, 0),
			(4, 23, 3, 1, 1700300000, 1700350000, 0, 0),
			(5, 23, 3, 2, 1700350000, 1700400000, 0, 0),
			(6, 23, 3, 3, 1700400000, 1700500000, 0, 0)`,
	})

	all, err := LoadChampionsRoundMilestonesAfter(dbPath, 0)
	if err != nil {
		t.Fatalf("LoadChampionsRoundMilestonesAfter(0) error = %v", err)
	}
	if len(all) != 4 {
		t.Fatalf("got %d milestones (%+v), want 4 (Round 1, 2, 3.1, 3.3)", len(all), all)
	}
	wantLabels := []string{"Round 1", "Round 2", "Round 3 (Registration)", "Round 3 (Finals)"}
	for i, m := range all {
		if m.RoundLabel() != wantLabels[i] {
			t.Errorf("milestone[%d].RoundLabel() = %q, want %q", i, m.RoundLabel(), wantLabels[i])
		}
		if m.Title != "Pisces Cup" || m.Course != "Hanshin Turf 2000m" {
			t.Errorf("milestone[%d] title/course = (%q, %q)", i, m.Title, m.Course)
		}
	}

	after, err := LoadChampionsRoundMilestonesAfter(dbPath, 3)
	if err != nil {
		t.Fatalf("LoadChampionsRoundMilestonesAfter(3) error = %v", err)
	}
	if len(after) != 2 || after[0].ID != 4 || after[1].ID != 6 {
		t.Fatalf("LoadChampionsRoundMilestonesAfter(3) = %+v, want IDs 4 and 6", after)
	}

	maxID, err := MaxPastChampionsRoundMilestoneID(dbPath, time.Unix(1700360000, 0).UTC())
	if err != nil {
		t.Fatalf("MaxPastChampionsRoundMilestoneID() error = %v", err)
	}
	if maxID != 4 {
		t.Errorf("MaxPastChampionsRoundMilestoneID() = %d, want 4", maxID)
	}
}

func TestLoadChampionsDetailedCourseSummary(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "master.mdb")

	schema := []string{
		`CREATE TABLE text_data (id INTEGER NOT NULL, category INTEGER NOT NULL, "index" INTEGER NOT NULL, text TEXT NOT NULL, PRIMARY KEY(category, "index"))`,
		`CREATE TABLE champions_race_condition (champions_id INTEGER NOT NULL, round_id INTEGER NOT NULL, race_instance_id INTEGER NOT NULL, race_condition_id INTEGER NOT NULL, PRIMARY KEY(champions_id, round_id))`,
		`CREATE TABLE race_instance (id INTEGER PRIMARY KEY, race_id INTEGER NOT NULL, time INTEGER NOT NULL)`,
		`CREATE TABLE race (id INTEGER PRIMARY KEY, course_set INTEGER NOT NULL)`,
		`CREATE TABLE race_course_set (id INTEGER PRIMARY KEY, race_track_id INTEGER NOT NULL, distance INTEGER NOT NULL, ground INTEGER NOT NULL, inout INTEGER NOT NULL, turn INTEGER NOT NULL)`,
		`CREATE TABLE race_condition (id INTEGER PRIMARY KEY, season INTEGER NOT NULL, weather INTEGER NOT NULL, ground INTEGER NOT NULL)`,
		`CREATE TABLE champions_round_schedule (id INTEGER PRIMARY KEY, champions_id INTEGER NOT NULL, round INTEGER NOT NULL, round_detail INTEGER NOT NULL, start_date INTEGER NOT NULL, end_date INTEGER NOT NULL, interval_start_time INTEGER NOT NULL, interval_end_time INTEGER NOT NULL)`,
	}

	createTestDB(t, dbPath, schema, []string{
		`INSERT INTO text_data VALUES
			(206, 206, 22, 'Aquarius Cup'),
			(206, 206, 15, 'Cancer Cup'),
			(206, 206, 11, 'Pisces Cup'),
			(206, 206, 19, 'Scorpio Cup'),
			(35, 35, 10006, 'Tokyo'),
			(35, 35, 10008, 'Kyoto'),
			(35, 35, 10009, 'Hanshin')`,
		`INSERT INTO race_course_set VALUES
			(201, 10006, 1600, 2, 1, 2),
			(202, 10009, 2200, 1, 2, 1),
			(203, 10009, 3200, 1, 4, 1),
			(204, 10008, 2200, 1, 3, 1)`,
		`INSERT INTO race_condition VALUES
			(1, 4, 4, 3),
			(2, 2, 2, 2),
			(3, 1, 3, 4),
			(4, 3, 5, 1)`,
		`INSERT INTO race VALUES (101, 201), (102, 202), (103, 203), (104, 204)`,
		`INSERT INTO race_instance VALUES (1, 101, 4), (2, 102, 3), (3, 103, 2), (4, 104, 1)`,
		`INSERT INTO champions_race_condition VALUES
			(22, 0, 1, 1),
			(15, 0, 2, 2),
			(11, 0, 3, 3),
			(19, 0, 4, 4)`,
		`INSERT INTO champions_round_schedule VALUES
			(1, 11, 1, 0, 1700000000, 1700100000, 0, 0),
			(2, 15, 1, 0, 1700100000, 1700200000, 0, 0),
			(3, 22, 1, 0, 1700200000, 1700300000, 0, 0),
			(4, 19, 1, 0, 1700300000, 1700400000, 0, 0)`,
	})

	milestones, err := LoadChampionsRoundMilestonesAfter(dbPath, 0)
	if err != nil {
		t.Fatalf("LoadChampionsRoundMilestonesAfter() error = %v", err)
	}
	want := []string{
		"Hanshin Turf 3200m Right (Outer to Inner / Spring / Rainy / Heavy / Afternoon)",
		"Hanshin Turf 2200m Right (Inner / Summer / Cloudy / Good / Evening)",
		"Tokyo Dirt 1600m Left (Winter / Snowy / Soft / Night)",
		"Kyoto Turf 2200m Right (Outer / Fall / Slightly Cloudy / Firm / Morning)",
	}
	if len(milestones) != len(want) {
		t.Fatalf("got %d milestones, want %d", len(milestones), len(want))
	}
	for i, m := range milestones {
		if m.Course != want[i] {
			t.Errorf("milestone[%d].Course = %q, want %q", i, m.Course, want[i])
		}
	}
}

func TestFormatCourseLabel(t *testing.T) {
	cases := []struct {
		name       string
		trackName  string
		trackID    int64
		surface    int64
		distance   int64
		inout      int64
		turn       int64
		raceTime   int64
		season     int64
		weather    int64
		condGround int64
		want       string
	}{
		{
			name:       "full 5-part conditions with inner",
			trackName:  "Nakayama",
			trackID:    10005,
			surface:    1,
			distance:   2000,
			inout:      courseAroundInner,
			turn:       1,
			raceTime:   raceTimeAfternoon,
			season:     1,
			weather:    weatherSunny,
			condGround: groundConditionGood,
			want:       "Nakayama Turf 2000m Right (Inner / Spring / Sunny / Firm / Afternoon)",
		},
		{
			name:       "courseAround None omitted",
			trackName:  "Chukyo",
			trackID:    10007,
			surface:    1,
			distance:   1200,
			inout:      courseAroundNone,
			turn:       2,
			raceTime:   raceTimeAfternoon,
			season:     4,
			weather:    weatherSunny,
			condGround: groundConditionGood,
			want:       "Chukyo Turf 1200m Left (Winter / Sunny / Firm / Afternoon)",
		},
		{
			name:       "outer and slightly cloudy with morning",
			trackName:  "Kyoto",
			trackID:    10008,
			surface:    1,
			distance:   3200,
			inout:      courseAroundOuter,
			turn:       1,
			raceTime:   raceTimeMorning,
			season:     5,
			weather:    subWeatherSlightlyCloudy,
			condGround: groundConditionSoft,
			want:       "Kyoto Turf 3200m Right (Outer / Spring / Slightly Cloudy / Good / Morning)",
		},
		{
			name:       "outer to inner with rainy heavy evening",
			trackName:  "Hanshin",
			trackID:    10009,
			surface:    1,
			distance:   3200,
			inout:      courseAroundOuterToInner,
			turn:       1,
			raceTime:   raceTimeEvening,
			season:     2,
			weather:    weatherRainy,
			condGround: groundConditionBad,
			want:       "Hanshin Turf 3200m Right (Outer to Inner / Summer / Rainy / Heavy / Evening)",
		},
		{
			name:       "dirt straight with snowy soft night",
			trackName:  "Niigata",
			trackID:    10003,
			surface:    2,
			distance:   1000,
			inout:      courseAroundNone,
			turn:       4,
			raceTime:   raceTimeNight,
			season:     3,
			weather:    weatherSnow,
			condGround: groundConditionHard,
			want:       "Niigata Dirt 1000m Straight (Fall / Snowy / Soft / Night)",
		},
		{
			name:       "none weather and ground omitted",
			trackName:  "Tokyo",
			trackID:    10006,
			surface:    1,
			distance:   2400,
			inout:      courseAroundNone,
			turn:       2,
			raceTime:   0,
			season:     1,
			weather:    weatherNone,
			condGround: groundConditionNone,
			want:       "Tokyo Turf 2400m Left (Spring)",
		},
		{
			name:       "empty track name fallback and cloudy",
			trackName:  "   ",
			trackID:    10099,
			surface:    1,
			distance:   1800,
			inout:      0,
			turn:       0,
			raceTime:   raceTimeAfternoon,
			season:     0,
			weather:    weatherCloudy,
			condGround: groundConditionNone,
			want:       "Track 10099 Turf 1800m (Cloudy / Afternoon)",
		},
		{
			name:       "no conditions omits parentheses",
			trackName:  "Hanshin",
			trackID:    10009,
			surface:    1,
			distance:   2000,
			inout:      courseAroundNone,
			turn:       0,
			raceTime:   0,
			season:     0,
			weather:    weatherNone,
			condGround: groundConditionNone,
			want:       "Hanshin Turf 2000m",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatCourseLabel(
				tc.trackName,
				tc.trackID,
				tc.surface,
				tc.distance,
				tc.inout,
				tc.turn,
				tc.raceTime,
				tc.season,
				tc.weather,
				tc.condGround,
			)
			if got != tc.want {
				t.Errorf("formatCourseLabel() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDiffCampaignEnrichment(t *testing.T) {
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "old.mdb")
	newPath := filepath.Join(dir, "new.mdb")

	schema := []string{
		`CREATE TABLE text_data (id INTEGER NOT NULL, category INTEGER NOT NULL, "index" INTEGER NOT NULL, text TEXT NOT NULL, PRIMARY KEY(category, "index"))`,
		`CREATE TABLE campaign_data (campaign_id INTEGER PRIMARY KEY, target_type INTEGER NOT NULL, target_id INTEGER NOT NULL, effect_type_1 INTEGER NOT NULL, effect_value_1 INTEGER NOT NULL, start_time INTEGER NOT NULL, end_time INTEGER NOT NULL)`,
		`CREATE TABLE campaign_single_race_add_reward (id INTEGER PRIMARY KEY, race_additional_reward_id INTEGER NOT NULL, item_category INTEGER NOT NULL, item_id INTEGER NOT NULL, reward_type INTEGER NOT NULL, reward_value INTEGER NOT NULL, reward_rate INTEGER NOT NULL)`,
	}

	createTestDB(t, oldPath, schema, []string{})
	createTestDB(t, newPath, schema, []string{
		`INSERT INTO text_data VALUES
			(187, 187, 97, 'Race Reward Star Piece'),
			(187, 187, 254, 'TP Cost Halved'),
			(187, 187, 288, 'Increased Rate for Winning Hot Spring Ticket Raffle'),
			(188, 188, 97, 'Raw desc 97'),
			(237, 237, 1, 'URA Finale'),
			(237, 237, 2, 'Unity Cup'),
			(4, 4, 104001, '[Authentic / 1928] Gold City'),
			(4, 4, 999999, 'Wrong Non-Type1 Reward')`,
		`INSERT INTO campaign_single_race_add_reward VALUES
			(1, 1, 102, 104001, 1, 5, 10000),
			(2, 1, 102, 999999, 2, 5, 10000),
			(3, 99, 102, 999999, 2, 5, 10000)`,
		`INSERT INTO campaign_data VALUES
			(97, 1, 0, 9, 1, 1700000000, 1700500000),
			(254, 1, 1, 4, 15, 1700100000, 1700600000),
			(288, 1, 2, 7, 1, 1700200000, 1700700000),
			(299, 1, 0, 9, 99, 1700300000, 1700800000)`,
	})

	res, err := DiffFiles(oldPath, newPath)
	if err != nil {
		t.Fatalf("DiffFiles() error = %v", err)
	}
	if len(res.Campaign.Added) != 4 {
		t.Fatalf("Campaign.Added count = %d, want 4 (%+v)", len(res.Campaign.Added), res.Campaign.Added)
	}

	byID := make(map[int64]CampaignEvent, len(res.Campaign.Added))
	for _, ev := range res.Campaign.Added {
		byID[ev.CampaignID] = ev
	}

	if got := byID[97]; got.TargetType != 1 || got.TargetID != 0 || got.EffectType1 != 9 || got.EffectValue1 != 1 || got.RewardName != "[Authentic / 1928] Gold City" {
		t.Errorf("unexpected campaign 97 enrichment: %+v", got)
	}
	if got := byID[254]; got.TargetType != 1 || got.TargetID != 1 || got.TargetName != "URA Finale" || got.EffectValue1 != 15 {
		t.Errorf("unexpected campaign 254 enrichment: %+v", got)
	}
	if got := byID[288]; got.TargetType != 1 || got.TargetID != 2 || got.TargetName != "Unity Cup" || got.EffectValue1 != 1 {
		t.Errorf("unexpected campaign 288 enrichment: %+v", got)
	}
	// reward_type != 1 must be ignored.
	if got := byID[299]; got.RewardName != "" {
		t.Errorf("campaign 299 should ignore reward_type != 1, got RewardName=%q", got.RewardName)
	}
}

func TestCampaignEventCustomAndDisplayText(t *testing.T) {
	cases := []struct {
		name       string
		ev         CampaignEvent
		wantCustom string
		wantHas    bool
		wantDisp   string
	}{
		{
			name:       "type 1 integer multiplier",
			ev:         CampaignEvent{CampaignID: 1, EffectType1: 1, EffectValue1: 200, Title: "Increased Rewards", Description: "Raw 188"},
			wantCustom: "Increased Career Rewards by 2x",
			wantHas:    true,
			wantDisp:   "Increased Career Rewards by 2x",
		},
		{
			name:       "type 1 single decimal",
			ev:         CampaignEvent{CampaignID: 2, EffectType1: 1, EffectValue1: 150},
			wantCustom: "Increased Career Rewards by 1.5x",
			wantHas:    true,
			wantDisp:   "Increased Career Rewards by 1.5x",
		},
		{
			name:       "type 1 two decimals",
			ev:         CampaignEvent{CampaignID: 3, EffectType1: 1, EffectValue1: 125},
			wantCustom: "Increased Career Rewards by 1.25x",
			wantHas:    true,
			wantDisp:   "Increased Career Rewards by 1.25x",
		},
		{
			name:       "type 1 leading zero decimal",
			ev:         CampaignEvent{CampaignID: 4, EffectType1: 1, EffectValue1: 105},
			wantCustom: "Increased Career Rewards by 1.05x",
			wantHas:    true,
			wantDisp:   "Increased Career Rewards by 1.05x",
		},
		{
			name:       "type 2 daily race tickets",
			ev:         CampaignEvent{CampaignID: 2, TargetType: 2, EffectType1: 2, EffectValue1: 3},
			wantCustom: "+3 Daily Race Tickets",
			wantHas:    true,
			wantDisp:   "+3 Daily Race Tickets",
		},
		{
			name:       "type 3 golshi or showtime falls back to category 187",
			ev:         CampaignEvent{CampaignID: 62, TargetType: 1, EffectType1: 3, EffectValue1: 1001, Title: "Showtime Mode", Description: "Raw 188"},
			wantCustom: "",
			wantHas:    false,
			wantDisp:   "Showtime Mode",
		},
		{
			name:       "type 4 tp cost all scenario",
			ev:         CampaignEvent{CampaignID: 124, TargetType: 1, TargetID: 0, EffectType1: 4, EffectValue1: 15},
			wantCustom: "TP Cost Reduced to 15 in All Scenario",
			wantHas:    true,
			wantDisp:   "TP Cost Reduced to 15 in All Scenario",
		},
		{
			name:       "type 4 tp cost specific scenario",
			ev:         CampaignEvent{CampaignID: 254, TargetType: 1, TargetID: 1, TargetName: "URA Finale", EffectType1: 4, EffectValue1: 15},
			wantCustom: "TP Cost Reduced to 15 in URA Finale",
			wantHas:    true,
			wantDisp:   "TP Cost Reduced to 15 in URA Finale",
		},
		{
			name:       "type 5 parent borrow",
			ev:         CampaignEvent{CampaignID: 23, TargetType: 1, EffectType1: 5, EffectValue1: 5},
			wantCustom: "Increased Parent Borrow to 5",
			wantHas:    true,
			wantDisp:   "Increased Parent Borrow to 5",
		},
		{
			name:       "type 7 hot spring all scenario",
			ev:         CampaignEvent{CampaignID: 123, TargetType: 1, TargetID: 0, EffectType1: 7, EffectValue1: 1},
			wantCustom: "Increased Hot Spring Ticket Chances in All Scenario",
			wantHas:    true,
			wantDisp:   "Increased Hot Spring Ticket Chances in All Scenario",
		},
		{
			name:       "type 7 hot spring unity cup",
			ev:         CampaignEvent{CampaignID: 288, TargetType: 1, TargetID: 2, TargetName: "Unity Cup", EffectType1: 7, EffectValue1: 1},
			wantCustom: "Increased Hot Spring Ticket Chances in Unity Cup",
			wantHas:    true,
			wantDisp:   "Increased Hot Spring Ticket Chances in Unity Cup",
		},
		{
			name:       "type 8 race bonus wins",
			ev:         CampaignEvent{CampaignID: 125, TargetType: 7, EffectType1: 8, EffectValue1: 0},
			wantCustom: "Increased Race Bonus Wins",
			wantHas:    true,
			wantDisp:   "Increased Race Bonus Wins",
		},
		{
			name:       "type 9 star piece",
			ev:         CampaignEvent{CampaignID: 97, TargetType: 1, EffectType1: 9, EffectValue1: 1, RewardName: "[Authentic / 1928] Gold City"},
			wantCustom: "Star Piece [Authentic / 1928] Gold City",
			wantHas:    true,
			wantDisp:   "Star Piece [Authentic / 1928] Gold City",
		},
		{
			name:       "type 11 all scenario bond point",
			ev:         CampaignEvent{CampaignID: 257, TargetType: 1, TargetID: 0, EffectType1: 11, EffectValue1: 150},
			wantCustom: "All Scenario Bond Point Increased by 1.5x",
			wantHas:    true,
			wantDisp:   "All Scenario Bond Point Increased by 1.5x",
		},
		{
			name:       "type 11 team trial bond point",
			ev:         CampaignEvent{CampaignID: 258, TargetType: 7, EffectType1: 11, EffectValue1: 150},
			wantCustom: "Team Trial Bond Point Increased by 1.5x",
			wantHas:    true,
			wantDisp:   "Team Trial Bond Point Increased by 1.5x",
		},
		{
			name:       "type 12 race retry",
			ev:         CampaignEvent{CampaignID: 191, TargetType: 1, EffectType1: 12, EffectValue1: 2},
			wantCustom: "Race Retry Increased to 2 Times",
			wantHas:    true,
			wantDisp:   "Race Retry Increased to 2 Times",
		},
		{
			name:       "type 13 parent borrow monies discount",
			ev:         CampaignEvent{CampaignID: 293, TargetType: 1, EffectType1: 13, EffectValue1: 50},
			wantCustom: "Parent Borrow Monies Discount by 50%",
			wantHas:    true,
			wantDisp:   "Parent Borrow Monies Discount by 50%",
		},
		{
			name:       "missing target falls back to category 187",
			ev:         CampaignEvent{CampaignID: 500, TargetType: 99, EffectType1: 4, EffectValue1: 15, Title: "Fallback Title", Description: "Raw 188"},
			wantCustom: "",
			wantHas:    false,
			wantDisp:   "Fallback Title",
		},
		{
			name:       "missing reward falls back to category 187",
			ev:         CampaignEvent{CampaignID: 501, TargetType: 1, EffectType1: 9, EffectValue1: 99, Title: "Race Reward Star Piece", Description: "Raw 188"},
			wantCustom: "",
			wantHas:    false,
			wantDisp:   "Race Reward Star Piece",
		},
		{
			name:       "empty category 187 falls back to Campaign #id ignoring category 188",
			ev:         CampaignEvent{CampaignID: 502, EffectType1: 99, Description: "Should Not Be Used"},
			wantCustom: "",
			wantHas:    false,
			wantDisp:   "Campaign #502",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotCustom, gotHas := tc.ev.CustomText()
			if gotHas != tc.wantHas || gotCustom != tc.wantCustom {
				t.Errorf("CustomText() = (%q, %v), want (%q, %v)", gotCustom, gotHas, tc.wantCustom, tc.wantHas)
			}
			if gotDisp := tc.ev.DisplayText(); gotDisp != tc.wantDisp {
				t.Errorf("DisplayText() = %q, want %q", gotDisp, tc.wantDisp)
			}
		})
	}
}

func createTestDB(t *testing.T, path string, ddls, inserts []string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open(%q) error = %v", path, err)
	}
	defer db.Close()

	for _, ddl := range ddls {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("exec DDL %q: %v", ddl, err)
		}
	}
	for _, ins := range inserts {
		if _, err := db.Exec(ins); err != nil {
			t.Fatalf("exec INSERT %q: %v", ins, err)
		}
	}
}
