#!/usr/bin/env python3
"""Verify gateway regression tests against isolated Go source overlays."""

import json
import subprocess
import tempfile
from pathlib import Path

BACKEND = Path(__file__).resolve().parents[1] / "backend"

# A test must pass on disk, then fail by name with only its mutation applied.
# Compile failures, no matching tests and stale anchors are not evidence.
CASES = (
    (
        "gateway/errorpolicy/response.go",
        "f := Failure{HTTPStatus: wire, Status: inferred}",
        "if wire == 413 { wire = 429 }; f := Failure{HTTPStatus: wire, Status: inferred}",
        "gateway/errorpolicy",
        "TestFailurePrecedence",
    ),
    (
        "provider/testing.go",
        "if !completed {",
        "if !completed && false {",
        "provider",
        "TestProbeCompletionRequired/missing",
    ),
    (
        "gateway/httpapi/ops_observation.go",
        "attempt.UpstreamEventStatusCode = ev.EventStatus",
        "attempt.Status = ev.EventStatus",
        "gateway/httpapi",
        "TestOpsOriginalEventAcrossRule",
    ),
    (
        "ops/upstream_event.go",
        "for i, ev := range e.UpstreamErrors {",
        "for i, ev := range e.UpstreamErrors { if i < len(e.UpstreamErrors) - 16 { continue }",
        "gateway/httpapi",
        "TestOpsAttemptVisibilityBeforeHiddenTerminal",
    ),
    (
        "gateway/generation/httpapi/handler.go",
        'h.GrokMedia(c, "videos_generations", "")',
        "",
        "app",
        "TestGatewayExecutionMatrix/grok_apikey__grok_videos_generations_video-generation_grok_videos_generations",
    ),
    (
        "gateway/provider/compat/text_ingress.go",
        "p.DispatchChat(ctx, protocol.ProtocolAnthropicMessages,",
        "p.DispatchChat(ctx, protocol.ProtocolOpenAIChatCompletions,",
        "app",
        "TestGatewayExecutionMatrix/kimi_apikey__openai_chat_completions_conversation_anthropic_messages",
    ),
    (
        "gateway/provider/selection/bound.go",
        "!s.openAIProviderMatchesSchedulingGroup(target, groupID)",
        "false",
        "gateway/provider/selection",
        "TestVideoOwnerCannotMigrate",
    ),
    (
        "gateway/httpapi/exchange/grok_media_execution.go",
        "observe(receipt)",
        "",
        "gateway/httpapi/exchange",
        "TestVideoCompletedBeforeDownloadFailure",
    ),
    (
        "gateway/generation/httpapi/grok_media.go",
        "result.ImageCount > 0 || result.VideoCount > 0",
        "result.ImageCount > 0",
        "gateway/generation/httpapi",
        "TestClaimedVideoSurvivesQueueOverflow",
    ),
    (
        "gateway/conversation/conversion.go",
        "!changed || !upstream.TakeRepair(ctx, upstream.RepairSignature)",
        "!changed",
        "gateway/conversation",
        "TestSignatureRepairBudgetAcrossAttempts",
    ),
    (
        "upstream/anthropic/response_converted.go",
        "out.HasUsage = summary.UsageState == protocol.UsageValid",
        "out.HasUsage = out.Usage.HasObservedTokens()",
        "upstream/anthropic",
        "TestConvertedReportedZero",
    ),
)


def check(package: str, name: str, overlay: Path | None = None) -> None:
    pattern = "/".join(f"^{part}$" for part in name.split("/"))
    command = ["go", "test", "-json", "-count=1", "-run", pattern]
    if overlay:
        command.append(f"-overlay={overlay}")
    result = subprocess.run(
        [*command, f"./internal/{package}"], cwd=BACKEND, text=True,
        stdout=subprocess.PIPE, timeout=180, check=False,
    )
    expected = "fail" if overlay else "pass"
    events = [json.loads(line) for line in result.stdout.splitlines()]
    observed = [e["Action"] for e in events if e.get("Test") == name]
    if result.returncode != int(bool(overlay)) or expected not in observed:
        raise SystemExit(f"{name} expected {expected}, got {observed}\n{result.stdout[-1800:]}")


def main() -> None:
    with tempfile.TemporaryDirectory(prefix="gateway-mutations-") as scratch:
        directory = Path(scratch).resolve()
        for source, original, replacement, package, name in CASES:
            path = BACKEND / "internal" / source
            text = path.read_text(encoding="utf-8")
            if text.count(original) != 1:
                raise SystemExit(f"Update mutation anchor for {source}")
            check(package, name)
            copy = directory / path.name
            copy.write_text(text.replace(original, replacement), encoding="utf-8")
            overlay = directory / "overlay.json"
            overlay.write_text(json.dumps({"Replace": {str(path): str(copy)}}), encoding="utf-8")
            check(package, name, overlay)
            print(f"Detected {name}", flush=True)


if __name__ == "__main__":
    main()
