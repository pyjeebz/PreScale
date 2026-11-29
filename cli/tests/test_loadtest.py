"""Tests for the pure logic of the prescale run load engine."""

import asyncio

import httpx

from prescale_cli.loadtest import (
    RouteStat,
    StageResult,
    _RateGate,
    _warmup_plan,
    analyze,
    build_targets,
    default_levels,
    detect_saturation,
    disallowed_targets,
    parse_sitemap,
    percentile,
    quantile_bounds,
    route_label,
    run_loadtest,
    wilson_bounds,
)


def _route(total, errors, latency, kind="5xx"):
    """A RouteStat with `total` requests, `errors` failures of `kind`, the rest
    successful at `latency` seconds."""
    rs = RouteStat(total=total, errors=errors)
    rs.latencies = [latency] * (total - errors)
    if errors:
        rs.error_kinds = {kind: errors}
    return rs


def _stage(users, routes):
    return StageResult(users=users, duration=5.0, routes=routes)


# --- percentile ---

def test_percentile_basic():
    vals = [1.0, 2.0, 3.0, 4.0, 5.0]
    assert percentile(vals, 0.0) == 1.0
    assert percentile(vals, 1.0) == 5.0
    assert percentile(vals, 0.5) == 3.0


def test_percentile_edges():
    assert percentile([], 0.95) == 0.0
    assert percentile([7.0], 0.95) == 7.0


# --- ramp ladder ---

def test_default_levels_caps_and_ends_at_max():
    levels = default_levels(50)
    assert levels[-1] == 50
    assert all(u <= 50 for u in levels)
    assert levels == sorted(levels)


def test_default_levels_custom_max_appended():
    assert default_levels(42)[-1] == 42


# --- route helpers (M3) ---

def test_route_label():
    assert route_label("https://app.com") == "/"
    assert route_label("https://app.com/api/search") == "/api/search"
    assert route_label("https://app.com/api/search?q=1") == "/api/search?q=1"


def test_build_targets_joins_dedupes_and_drops_cross_origin():
    targets = build_targets(
        "https://app.com",
        paths=["/a", "/b", "/a"],
        extra=["https://app.com/c", "https://evil.com/x"],
    )
    assert targets == [
        "https://app.com/",
        "https://app.com/a",
        "https://app.com/b",
        "https://app.com/c",
    ]


def test_build_targets_single_when_no_paths():
    assert build_targets("https://app.com") == ["https://app.com/"]


def test_build_targets_dedupes_root_slash_variants():
    targets = build_targets("https://app.com", extra=["https://app.com/"])
    assert targets == ["https://app.com/"]


def test_parse_sitemap_filters_same_origin():
    xml = (
        '<?xml version="1.0"?>'
        '<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">'
        "<url><loc>https://app.com/</loc></url>"
        "<url><loc>https://app.com/pricing</loc></url>"
        "<url><loc>https://other.com/x</loc></url>"
        "</urlset>"
    )
    assert parse_sitemap(xml, "https://app.com") == [
        "https://app.com/",
        "https://app.com/pricing",
    ]


def test_parse_sitemap_handles_garbage():
    assert parse_sitemap("not xml", "https://app.com") == []


# --- analysis ---

def test_analyze_detects_error_onset():
    stages = [
        _stage(10, {"/": _route(1000, 0, 0.05)}),
        _stage(50, {"/": _route(1000, 0, 0.08)}),
        _stage(100, {"/": _route(1000, 200, 0.10)}),  # 20% errors -> onset
    ]
    report = analyze(stages, latency_wall=2.0, error_threshold=0.02)
    assert report.onset_users == 100
    assert report.onset_reason == "errors"
    assert report.survives_users == 50
    assert report.culprit_route == "/"
    assert "5xx" in report.bottleneck


def test_analyze_detects_latency_wall():
    stages = [
        _stage(10, {"/": _route(1000, 0, 0.05)}),
        _stage(50, {"/": _route(1000, 0, 3.0)}),  # p95 = 3s > 2s wall -> onset
    ]
    report = analyze(stages, latency_wall=2.0, error_threshold=0.02)
    assert report.onset_users == 50
    assert report.onset_reason == "latency"
    assert report.survives_users == 10


def test_analyze_survives_everything():
    stages = [_stage(10, {"/": _route(1000, 0, 0.05)}),
              _stage(100, {"/": _route(1000, 0, 0.06)})]
    report = analyze(stages, latency_wall=2.0, error_threshold=0.02)
    assert report.onset_users is None
    assert report.survives_users == 100
    assert report.bottleneck is None


def test_analyze_fails_immediately():
    stages = [_stage(10, {"/": _route(1000, 500, 0.05)})]
    report = analyze(stages, latency_wall=2.0, error_threshold=0.02)
    assert report.onset_users == 10
    assert report.survives_users == 0


def test_routes_queueing_behind_one_process_blame_the_costly_one():
    # One Node process: the slow search blocks "/", which then queues longest.
    stages = [
        _stage(1, {"/": _route(100, 0, 0.004), "/api/search": _route(100, 0, 0.060)}),
        _stage(50, {"/": _route(100, 0, 5.2), "/api/search": _route(100, 0, 4.0)}),
    ]
    report = analyze(stages, latency_wall=2.0, error_threshold=0.05)
    assert report.culprit_route == "/api/search"


def test_analyze_attributes_culprit_route():
    # one healthy route, one failing route in the same stage
    stages = [
        _stage(10, {"/": _route(500, 0, 0.05), "/api/search": _route(500, 0, 0.05)}),
        _stage(50, {"/": _route(500, 0, 0.05),
                    "/api/search": _route(500, 300, 0.05)}),  # this route breaks
    ]
    report = analyze(stages, latency_wall=2.0, error_threshold=0.02)
    assert report.onset_users == 50
    assert report.culprit_route == "/api/search"
    assert report.survives_users == 10


# --- saturation + richer inference (M4) ---

def _lvl(users, rps, latency=0.05, errors=0, kind="5xx"):
    """A stage with a known rps (duration=1s) and uniform latency."""
    rs = RouteStat(total=rps, errors=errors)
    rs.latencies = [latency] * (rps - errors)
    if errors:
        rs.error_kinds = {kind: errors}
    return StageResult(users=users, duration=1.0, routes={"/": rs})


def test_detect_saturation_plateau():
    stages = [_lvl(1, 100), _lvl(5, 400), _lvl(10, 440), _lvl(20, 450)]
    info = detect_saturation(stages)
    assert info.saturated
    assert info.knee_users == 5
    assert info.peak_rps == 450


def test_detect_saturation_still_climbing():
    stages = [_lvl(1, 100), _lvl(5, 250), _lvl(10, 500), _lvl(20, 1000)]
    assert detect_saturation(stages).saturated is False


def test_detect_saturation_needs_three_levels():
    assert detect_saturation([_lvl(1, 100), _lvl(5, 400)]).saturated is False


def test_analyze_saturation_refines_latency_hint():
    stages = [
        _lvl(1, 100, latency=0.05),
        _lvl(5, 400, latency=0.1),
        _lvl(10, 440, latency=0.5),
        _lvl(20, 450, latency=3.0),  # p95 3s > wall -> latency onset; rps plateaued
    ]
    report = analyze(stages, latency_wall=2.0, error_threshold=0.02)
    assert report.onset_reason == "latency"
    assert report.saturated
    assert "ceiling" in report.bottleneck.lower()


def test_503_refinement():
    bad = RouteStat(total=1000, errors=200)
    bad.latencies = [0.05] * 800
    bad.error_kinds = {"5xx": 200}
    bad.status_counts = {200: 800, 503: 200}
    stages = [
        _lvl(10, 500), _lvl(50, 500),
        StageResult(users=100, duration=1.0, routes={"/api": bad}),
    ]
    report = analyze(stages, latency_wall=2.0, error_threshold=0.02)
    assert "503" in report.bottleneck


def test_marginal_when_only_top_level_wobbles():
    stages = [_lvl(10, 1000), _lvl(20, 1000, errors=30)]  # 3% errors at top only
    report = analyze(stages, latency_wall=2.0, error_threshold=0.02)
    assert report.onset_users == 20
    assert report.max_tested == 20
    assert report.marginal is True


def test_rate_capped_suppresses_saturation():
    stages = [_lvl(1, 100), _lvl(5, 400), _lvl(10, 440), _lvl(20, 450)]  # would plateau
    report = analyze(stages, latency_wall=2.0, error_threshold=0.02, rate_capped=True)
    assert report.saturated is False


# --- M5 safety rails ---

def test_rate_gate_paces_starts():
    gate = _RateGate(50)  # 50 rps -> 20ms between starts

    async def fire_five():
        loop = asyncio.get_running_loop()
        deadline = loop.time() + 100
        t0 = loop.time()
        for _ in range(5):
            await gate.wait(deadline)
        return loop.time() - t0

    elapsed = asyncio.run(fire_five())
    assert elapsed >= 0.06  # 4 gaps * 20ms, with slack for scheduling


def test_robots_disallowed_filtering():
    robots = "User-agent: *\nDisallow: /api\n"
    targets = [
        "https://app.com/",
        "https://app.com/api/search",
        "https://app.com/pricing",
    ]
    assert disallowed_targets(robots, targets, "prescale/0.1.0") == [
        "https://app.com/api/search",
    ]


def test_robots_empty_allows_all():
    targets = ["https://app.com/", "https://app.com/api"]
    assert disallowed_targets("", targets, "prescale/0.1.0") == []


# --- warmup (M1.1) ---

def test_warmup_plan_is_low_and_brief():
    assert _warmup_plan([1, 5, 200], 5.0) == (10, 2.0)   # low level, capped at ~2s
    assert _warmup_plan([2], 0.5) == (2, 0.5)            # never longer than a stage


def _counting_transport(counter):
    def handler(request):
        counter.append(1)
        return httpx.Response(200, text="ok")
    return httpx.MockTransport(handler)


def test_warmup_sends_extra_traffic_but_is_discarded():
    targets = ["http://t/"]
    with_warmup, without = [], []
    s1, _ = asyncio.run(run_loadtest(
        targets, levels=[2], stage_seconds=0.02, warmup=True,
        transport=_counting_transport(with_warmup)))
    s2, _ = asyncio.run(run_loadtest(
        targets, levels=[2], stage_seconds=0.02, warmup=False,
        transport=_counting_transport(without)))
    assert len(s1) == 1 and len(s2) == 1        # warmup is never a returned stage
    # Traffic beyond the measured stage and the one preflight request. Comparing
    # each run with its own counts (not the two runs' totals, which vary with
    # machine speed) keeps this deterministic.
    extra_with = len(with_warmup) - s1[0].total - 1
    extra_without = len(without) - s2[0].total - 1
    assert extra_with > 0                       # warmup did send extra traffic
    assert extra_without < extra_with           # and only warmup does


# --- confidence band (M1.2) ---

def test_wilson_bounds_bracket_proportion():
    lo, hi = wilson_bounds(50, 100)
    assert lo < 0.5 < hi
    lo0, hi0 = wilson_bounds(0, 100)
    assert lo0 < 1e-6 and hi0 > 0
    assert wilson_bounds(0, 0) == (0.0, 0.0)


def test_quantile_bounds_bracket_point():
    vals = [float(i) for i in range(100)]
    lo, hi = quantile_bounds(vals, 0.95)
    assert lo <= 95 <= hi
    assert quantile_bounds([], 0.95) == (0.0, 0.0)
    assert quantile_bounds([7.0], 0.95) == (7.0, 7.0)


def test_confidence_band_tight_when_failure_is_decisive():
    stages = [
        _stage(10, {"/": _route(2000, 0, 0.05)}),
        _stage(50, {"/": _route(2000, 0, 0.05)}),
        _stage(100, {"/": _route(2000, 1000, 0.05)}),  # 50% errors — unambiguous
    ]
    report = analyze(stages, latency_wall=2.0, error_threshold=0.02)
    assert report.survives_users == 50
    assert (report.survives_low, report.survives_high) == (50, 50)
    assert report.stable is True


def test_confidence_band_widens_when_onset_is_marginal():
    stages = [
        _stage(10, {"/": _route(200, 0, 0.05)}),
        _stage(50, {"/": _route(200, 6, 0.05)}),  # 3% on n=200 — CI straddles 2%
    ]
    report = analyze(stages, latency_wall=2.0, error_threshold=0.02)
    assert report.onset_users == 50
    assert report.survives_users == 10
    assert (report.survives_low, report.survives_high) == (10, 50)
    assert report.stable is False


def test_small_error_free_stages_do_not_collapse_the_band():
    # Early stages of a slow app see few requests; zero errors there isn't a failure.
    stages = [
        _stage(1, {"/": _route(30, 0, 0.05)}),
        _stage(10, {"/": _route(60, 0, 0.05)}),
        _stage(50, {"/": _route(2000, 0, 0.05)}),
        _stage(100, {"/": _route(2000, 1000, 0.05)}),
    ]
    report = analyze(stages, latency_wall=2.0, error_threshold=0.02)
    assert report.survives_users == 50
    assert (report.survives_low, report.survives_high) == (50, 50)


def test_small_stage_with_errors_still_widens_the_band():
    stages = [
        _stage(1, {"/": _route(30, 1, 0.05)}),  # 1 error in 30: can't rule out 2%+
        _stage(50, {"/": _route(2000, 0, 0.05)}),
        _stage(100, {"/": _route(2000, 1000, 0.05)}),
    ]
    report = analyze(stages, latency_wall=2.0, error_threshold=0.02)
    assert report.survives_low == 0 and report.survives_high == 50


# --- repeat + think-time + repeatability (M1.3–M1.5) ---

def test_repeat_pools_samples_per_level():
    counter = []
    stages, _ = asyncio.run(run_loadtest(
        ["http://t/"], levels=[2], stage_seconds=0.02, warmup=False, repeat=3,
        transport=_counting_transport(counter)))
    assert len(stages) == 1
    assert stages[0].samples == 3        # three ramps pooled into the one level


def test_repeat_does_not_restart_the_ramp_after_a_hard_stop():
    def failing(request):
        return httpx.Response(500, text="boom")

    stages, _ = asyncio.run(run_loadtest(
        ["http://t/"], levels=[1, 2, 3], stage_seconds=0.02, warmup=False,
        repeat=3, preflight=False, transport=httpx.MockTransport(failing)))
    # 100% errors at the first level trip the hard stop, and no later ramp
    # climbs back up to that level.
    assert [s.users for s in stages] == [1]
    assert stages[0].samples == 1


def test_think_time_throttles_a_worker():
    fast, slow = [], []
    asyncio.run(run_loadtest(["http://t/"], levels=[1], stage_seconds=0.1, warmup=False,
                             transport=_counting_transport(fast)))
    asyncio.run(run_loadtest(["http://t/"], levels=[1], stage_seconds=0.1, warmup=False,
                             think_time=0.05, transport=_counting_transport(slow)))
    assert len(slow) < len(fast)


def test_verdict_is_deterministic():
    stages = [_stage(10, {"/": _route(200, 0, 0.05)}),
              _stage(50, {"/": _route(200, 6, 0.05)})]
    a = analyze(stages, latency_wall=2.0, error_threshold=0.02)
    b = analyze(stages, latency_wall=2.0, error_threshold=0.02)
    assert (a.survives_users, a.survives_low, a.survives_high, a.stable) == \
           (b.survives_users, b.survives_low, b.survives_high, b.stable)


# --- load-generator saturation ---

def test_blocked_event_loop_is_reported_as_generator_saturation():
    import time

    def slow_sync_handler(request):
        time.sleep(0.12)  # blocks the event loop, like a CPU-bound load generator
        return httpx.Response(200, text="ok")

    stages, _ = asyncio.run(run_loadtest(
        ["http://t/"], levels=[2], stage_seconds=0.5, warmup=False,
        transport=httpx.MockTransport(slow_sync_handler)))
    assert stages[0].loop_lag_ms >= 100
    from prescale_cli.loadtest import generator_saturation
    assert generator_saturation(stages)[0] == 2


def test_normal_stage_is_not_flagged():
    async def network_like(request):  # waits like a real server, so the loop stays free
        await asyncio.sleep(0.01)
        return httpx.Response(200, text="ok")

    stages, _ = asyncio.run(run_loadtest(
        ["http://t/"], levels=[2], stage_seconds=0.3, warmup=False,
        transport=httpx.MockTransport(network_like)))
    from prescale_cli.loadtest import generator_saturation
    assert generator_saturation(stages) is None


def test_saturation_becomes_a_result_warning():
    from prescale_cli.result import build_result
    stage = _stage(50, {"/": _route(500, 0, 0.05)})
    stage.loop_lag_ms = 240.0
    report = analyze([stage], latency_wall=2.0, error_threshold=0.02)
    result = build_result(report, url="http://t/", targets=["http://t/"], config={}, warning=None)
    assert "own machine was the bottleneck from ~50 users" in result["warning"]


def test_saturation_after_the_breaking_point_is_ignored():
    from prescale_cli.loadtest import generator_saturation
    ok = _stage(50, {"/": _route(2000, 0, 0.05)})
    broken = _stage(100, {"/": _route(2000, 1000, 0.05)})
    broken.loop_lag_ms = 800.0  # churning through failures after the onset
    assert generator_saturation([ok, broken], up_to=100) == (100, 800.0)
    beyond = _stage(150, {"/": _route(2000, 1500, 0.05)})
    beyond.loop_lag_ms = 900.0
    assert generator_saturation([ok, broken, beyond], up_to=50) is None
