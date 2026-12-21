#!/usr/bin/env python3
"""Read-only Sippy failure report for configured MCO Prow jobs."""

import argparse
import json
import os
import re
import sys
import time
from collections import defaultdict
from datetime import datetime, timezone
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode
from urllib.request import Request, urlopen

PROW = "https://prow.ci.openshift.org"
CONFIGURED_URL = PROW + "/configured-jobs/openshift/machine-config-operator"
SIPPY = "https://sippy.dptools.openshift.org"
JOB_PREFIX = "ci-openshift-machine-config-operator-"
VERSION = re.compile(r"^(\d+)\.(\d+)$")
BRANCH = re.compile(r"machine-config-operator-release-(\d+\.\d+)(?:-|$)")
FAILURE_RESULTS = {"F", "f", "I", "U", "N", "n"}
COMPLETE_RESULTS = FAILURE_RESULTS | {"S", "A"}
JOB_TYPES = ("periodic", "postsubmit", "presubmit")


class CollectionError(Exception):
    pass


def request_json(url, timeout=60):
    try:
        data = request_text(url, timeout)
        return json.loads(data)
    except json.JSONDecodeError as exc:
        raise CollectionError(f"Invalid JSON from {url}: {exc}") from exc


def request_text(url, timeout=60):
    request = Request(url, headers={"User-Agent": "mco-regression-report/1.0"})
    for attempt in range(3):
        try:
            with urlopen(request, timeout=timeout) as response:
                return response.read().decode("utf-8")
        except HTTPError as exc:
            if exc.code not in (429, 500, 502, 503, 504) or attempt == 2:
                raise CollectionError(f"HTTP {exc.code} fetching {url}") from exc
        except (URLError, TimeoutError, OSError) as exc:
            if attempt == 2:
                raise CollectionError(f"Could not fetch {url}: {exc}") from exc
        time.sleep(0.5 * (attempt + 1))
    raise CollectionError(f"Could not fetch {url}")


def extract_jobs(html):
    match = re.search(r"\blet\s+includedRepos\s*=\s*", html)
    if not match:
        raise CollectionError(
            "Prow page has no includedRepos JSON; its format may have changed"
        )
    try:
        repos, _ = json.JSONDecoder().raw_decode(html[match.end() :])
        jobs = []
        for repo in repos:
            if repo.get("name") != "machine-config-operator":
                continue
            for item in repo["jobs"]:
                name, kind = item["name"], item["type"]
                if kind in JOB_TYPES and isinstance(name, str):
                    jobs.append(
                        {
                            "name": name,
                            "type": kind,
                            "branch": job_branch(name),
                            "history_url": PROW + item.get("jobHistoryLink", ""),
                        }
                    )
    except (ValueError, TypeError, KeyError) as exc:
        raise CollectionError(f"Invalid configured-jobs data: {exc}") from exc
    if not jobs:
        raise CollectionError("No configured MCO jobs found in Prow response")
    return list({job["name"]: job for job in jobs}.values())


def job_branch(name):
    match = BRANCH.search(name)
    if match:
        return match.group(1)
    if "machine-config-operator-main-" in name:
        return "main"
    return "unmatched"


def version_key(version):
    match = VERSION.fullmatch(version)
    return tuple(map(int, match.groups())) if match else None


def ocp_releases(payload):
    if not isinstance(payload, dict) or not isinstance(payload.get("releases"), list):
        raise CollectionError("Sippy release response has no releases list")
    attrs = payload.get("release_attrs", {})
    releases = []
    for release in payload["releases"]:
        key = version_key(release) if isinstance(release, str) else None
        if key and key >= (4, 13):
            if attrs and attrs.get(release, {}).get("product") != "OCP":
                continue
            releases.append(release)
    return sorted(set(releases), key=version_key)


def parse_timestamp(value):
    try:
        if isinstance(value, (float, int)):
            return datetime.fromtimestamp(value / 1000, tz=timezone.utc)
        parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
        if parsed.tzinfo is None:
            raise ValueError("timestamp has no timezone")
        return parsed.astimezone(timezone.utc)
    except (ValueError, TypeError, AttributeError, OverflowError) as exc:
        raise CollectionError(f"Invalid Sippy timestamp: {value!r}") from exc


def run_key(run):
    prow_id = str(run.get("prow_id", ""))
    tie_breaker = (0, int(prow_id)) if prow_id.isdigit() else (1, prow_id)
    return (parse_timestamp(run.get("timestamp")), tie_breaker)


def test_names(run, field):
    if field not in run:
        raise CollectionError(f"Sippy run is missing {field}")
    names = run[field]
    if names is None:
        return []
    if not isinstance(names, list) or not all(isinstance(name, str) for name in names):
        raise CollectionError(f"Invalid Sippy {field}")
    return names


def load_catalog(paths):
    """Read test specifications produced by machine-config-tests-ext list."""
    names = set()
    for path in paths:
        try:
            with open(path, encoding="utf-8") as source:
                specs = json.load(source)
        except (OSError, UnicodeError, json.JSONDecodeError) as exc:
            raise CollectionError(f"Cannot read test catalog {path}: {exc}") from exc
        if not isinstance(specs, list) or not specs:
            raise CollectionError(f"Test catalog {path} must be a non-empty JSON array")
        for spec in specs:
            if (
                not isinstance(spec, dict)
                or not isinstance(spec.get("name"), str)
                or not spec["name"].strip()
            ):
                raise CollectionError(
                    f"Test catalog {path} contains a spec without a name"
                )
            names.add(spec["name"])
    return names


def filter_item(field, operator, value):
    return {"field": field, "operator": operator, "value": value}


class SippyClient:
    def __init__(self, page_size=250):
        self.page_size = page_size

    def pages(self, release, filters):
        page = 0
        while True:
            params = {
                "release": release,
                "filter": json.dumps({"logicOperator": "and", "items": filters}),
                "perPage": self.page_size,
                "page": page,
                "sortField": "timestamp",
                "sort": "desc",
            }
            url = SIPPY + "/api/jobs/runs?" + urlencode(params)
            response = request_json(url)
            if not isinstance(response, dict) or not isinstance(
                response.get("rows"), list
            ):
                raise CollectionError(f"Invalid job-runs response for {release}")
            rows = response["rows"]
            total = response.get("total_rows")
            if not isinstance(total, int) or total < 0 or response.get("page") != page:
                raise CollectionError(f"Invalid job-runs pagination for {release}")
            if not rows and page * self.page_size < total:
                raise CollectionError(f"Incomplete job-runs page {page} for {release}")
            yield rows
            if (page + 1) * self.page_size >= total:
                break
            page += 1

    def run_outputs(self, prow_id):
        """Fetch Sippy's failure output for one exact Prow run."""
        prow_id = str(prow_id)
        if not re.fullmatch(r"[0-9]+", prow_id):
            raise CollectionError(f"Invalid Prow run ID: {prow_id!r}")
        url = SIPPY + "/api/job/run/summary?" + urlencode({"prow_job_run_id": prow_id})
        summary = request_json(url)
        if not isinstance(summary, dict) or str(summary.get("id")) != prow_id:
            raise CollectionError(f"Invalid Sippy job summary for run {prow_id}")
        outputs = summary.get("testFailures")
        if outputs is None:
            return {}
        if not isinstance(outputs, dict) or not all(
            isinstance(name, str) and isinstance(output, str)
            for name, output in outputs.items()
        ):
            raise CollectionError(f"Invalid Sippy test outputs for run {prow_id}")
        return outputs


def collect_runs(client, bucket, names):
    """Retain only the latest finished (or latest running) run for each job."""
    found = {}
    if len(names) == 1:
        filters = [filter_item("job", "equals", next(iter(names)))]
    else:
        filters = [filter_item("job", "contains", JOB_PREFIX)]
    for page in client.pages(bucket, filters):
        for run in page:
            if run.get("job") in names:
                key = run_key(
                    run
                )  # Reject invalid timestamps rather than guess the latest.
                previous = found.get(run["job"])
                is_running = run.get("overall_result") == "R"
                if (
                    previous is None
                    or (previous.get("overall_result") == "R" and not is_running)
                    or (
                        (previous.get("overall_result") == "R") == is_running
                        and key > run_key(previous)
                    )
                ):
                    found[run["job"]] = run
        if (
            page
            and names <= found.keys()
            and all(run.get("overall_result") != "R" for run in found.values())
        ):
            # Pages are ordered by timestamp, not Prow ID. Continue past ties so
            # a later page cannot contain a newer ID with the same timestamp.
            oldest_found = min(run_key(run)[0] for run in found.values())
            if parse_timestamp(page[-1].get("timestamp")) < oldest_found:
                break
    return {name: [run] for name, run in found.items()}


def build_report(client, jobs, releases, selected_releases=None):
    release_set = set(releases)
    if selected_releases is not None:
        jobs = [job for job in jobs if job["branch"] in selected_releases]
    else:
        jobs = [
            job
            for job in jobs
            if not version_key(job["branch"]) or version_key(job["branch"]) >= (4, 13)
        ]

    buckets = sorted(
        {job["branch"] for job in jobs if job["branch"] in release_set},
        key=version_key,
    )
    if any(job["type"] == "presubmit" for job in jobs):
        buckets.append("Presubmits")

    candidates = defaultdict(list)
    errors = {}
    for bucket in buckets:
        names = {
            job["name"]
            for job in jobs
            if job["branch"] == bucket
            or (bucket == "Presubmits" and job["type"] == "presubmit")
        }
        print(
            f"Querying Sippy {bucket} ({len(names)} configured jobs)...",
            file=sys.stderr,
        )
        try:
            for name, rows in collect_runs(client, bucket, names).items():
                candidates[name].extend((bucket, row) for row in rows)
        except CollectionError as exc:
            errors[bucket] = str(exc)

    report = {
        "generated_at": datetime.now(timezone.utc).isoformat(),
        "configured_jobs_url": CONFIGURED_URL,
        "scope": "Failures from the latest completed run available in Sippy for each job.",
        "jobs": [],
        "errors": errors,
    }
    for job in sorted(
        jobs,
        key=lambda x: (
            version_key(x["branch"]) or (9999, 0),
            x["branch"],
            x["type"],
            x["name"],
        ),
    ):
        record = dict(job)
        record["release_mapping"] = (
            "branch" if job["branch"] in release_set else "unmapped"
        )
        applicable = [
            b
            for b in (job["branch"], "Presubmits")
            if b in buckets and (b != "Presubmits" or job["type"] == "presubmit")
        ]
        failed_buckets = [bucket for bucket in applicable if bucket in errors]
        if failed_buckets:
            record.update(
                status="query_error", errors=[errors[b] for b in failed_buckets]
            )
            report["jobs"].append(record)
            continue
        runs = candidates[job["name"]]
        finished_or_unknown = [
            (bucket, run) for bucket, run in runs if run.get("overall_result") != "R"
        ]
        if not finished_or_unknown:
            record["status"] = (
                "no_completed_sippy_run" if runs else "no_recent_sippy_data"
            )
            if runs:
                record["note"] = "Only running results were returned"
            elif not applicable:
                record["note"] = "No matching Sippy release bucket"
            report["jobs"].append(record)
            continue
        bucket, latest = max(finished_or_unknown, key=lambda pair: run_key(pair[1]))
        record["sippy_release"] = bucket
        record["latest_run"] = {
            key: latest.get(key)
            for key in ("prow_id", "timestamp", "overall_result", "url")
        }
        result = latest.get("overall_result")
        if result not in COMPLETE_RESULTS:
            message = f"Unrecognized job result: {result!r}"
            record.update(status="query_error", errors=[message])
            report["errors"][f"{bucket}:{job['name']}"] = message
        elif result == "S":
            record["status"] = "passed"
        elif result == "A":
            record["status"] = "aborted"
        else:
            try:
                titles = sorted(set(test_names(latest, "failed_test_names")))
            except CollectionError as exc:
                record.update(status="query_error", errors=[str(exc)])
                report["errors"][f"{bucket}:{job['name']}"] = str(exc)
                report["jobs"].append(record)
                continue
            if not titles:
                record["status"] = "warning_no_test_titles"
            else:
                record["status"] = "failed"
                record["tests"] = [{"title": title} for title in titles]
        report["jobs"].append(record)
    return report


def group_failures(report, catalog, catalog_paths):
    """Group only failures whose exact titles appear in the catalog."""
    tests = defaultdict(list)
    statuses = defaultdict(int)
    for job in report["jobs"]:
        if job["status"] not in ("passed", "failed"):
            statuses[job["status"]] += 1
        for test in job.get("tests", []):
            if test["title"] not in catalog:
                continue
            occurrence = {
                "job": job["name"],
                "job_type": job["type"],
                "branch": job["branch"],
                "release_mapping": job["release_mapping"],
                "sippy_release": job["sippy_release"],
                "latest_run": job["latest_run"],
            }
            tests[test["title"]].append(occurrence)

    def grouped(items):
        groups = []
        for title, occurrences in sorted(items.items()):
            groups.append(
                {
                    "title": title,
                    "job_count": len({item["job"] for item in occurrences}),
                    "branches": sorted(
                        {item["branch"] for item in occurrences},
                        key=lambda branch: (version_key(branch) or (9999, 0), branch),
                    ),
                    "occurrences": sorted(
                        occurrences,
                        key=lambda item: (
                            version_key(item["branch"]) or (9999, 0),
                            item["branch"],
                            item["job_type"],
                            item["job"],
                        ),
                    ),
                }
            )
        return groups

    return {
        "generated_at": report["generated_at"],
        "configured_jobs_url": report["configured_jobs_url"],
        "scope": report["scope"],
        "catalogs": list(catalog_paths),
        "catalog_test_count": len(catalog),
        "tests": grouped(tests),
        "coverage": {
            "jobs": len(report["jobs"]),
            "statuses": dict(sorted(statuses.items())),
        },
        "errors": report["errors"],
    }


def add_failure_outputs(report, client):
    """Add output from each occurrence's exact run, querying each run only once."""
    summaries = {}
    for group in report["tests"]:
        for occurrence in group["occurrences"]:
            prow_id = str(occurrence["latest_run"].get("prow_id"))
            if prow_id not in summaries:
                try:
                    summaries[prow_id] = (client.run_outputs(prow_id), None)
                except CollectionError as exc:
                    summaries[prow_id] = (None, str(exc))
                    report["errors"][f"output:{prow_id}"] = str(exc)
            outputs, error = summaries[prow_id]
            if error:
                occurrence["failure_output"] = None
                occurrence["failure_output_status"] = "error"
            else:
                output = outputs.get(group["title"])
                occurrence["failure_output"] = (
                    output if output and output.strip() else None
                )
                occurrence["failure_output_status"] = (
                    "available"
                    if occurrence["failure_output"] is not None
                    else "unavailable"
                )


def group_failures_by_job(report):
    """Invert test groups so each job contains its catalog-matched failures."""
    jobs = {}
    for group in report["tests"]:
        for occurrence in group["occurrences"]:
            name = occurrence["job"]
            if name not in jobs:
                jobs[name] = {
                    "name": name,
                    "type": occurrence["job_type"],
                    "branch": occurrence["branch"],
                    "release_mapping": occurrence["release_mapping"],
                    "sippy_release": occurrence["sippy_release"],
                    "latest_run": occurrence["latest_run"],
                    "tests": [],
                }
            jobs[name]["tests"].append(
                {
                    "title": group["title"],
                    "failure_output": occurrence.get("failure_output"),
                    "failure_output_status": occurrence.get("failure_output_status"),
                }
            )

    ordered_jobs = sorted(
        jobs.values(),
        key=lambda item: (
            version_key(item["branch"]) or (9999, 0),
            item["branch"],
            item["type"],
            item["name"],
        ),
    )
    for job in ordered_jobs:
        job["tests"].sort(key=lambda test: test["title"])

    grouped = {
        key: report[key]
        for key in (
            "generated_at",
            "configured_jobs_url",
            "scope",
            "catalogs",
            "catalog_test_count",
            "coverage",
            "errors",
        )
        if key in report
    }
    grouped["jobs"] = ordered_jobs
    return grouped


def use_bold(mode):
    if mode == "always":
        return True
    if mode == "never":
        return False
    return (
        sys.stdout.isatty()
        and not os.environ.get("NO_COLOR")
        and os.environ.get("TERM") != "dumb"
    )


def print_report(report, bold=None):
    if bold is None:
        bold = use_bold("auto")

    def label(text):
        return f"\033[1m{text}\033[0m" if bold else text

    def print_failure_output(test, indent):
        output = test.get("failure_output")
        if output:
            print(f"{indent}{label('Failure output (up to the last 256 bytes):')}")
            for line in output.splitlines():
                print(f"{indent}  {line}")
        else:
            status = test.get("failure_output_status")
            reason = "Sippy request failed" if status == "error" else "not available"
            print(f"{indent}{label('Failure output:')} {reason}")

    print("MCO test regression report")
    print(report["scope"])

    print("Branch is not proof of payload release.")

    group_by = "jobs" if "jobs" in report else "tests"
    groups = report.get(group_by, [])
    heading = (
        "MCO jobs with test failures" if group_by == "jobs" else "MCO test failures"
    )
    print(f"\n## {heading}")
    if not groups:
        print("  None observed.")
    for group in groups:
        print(
            "\n-------------------------------------------------------------------------------------------------------"
        )
        if group_by == "jobs":
            print(f"\n{label('Job:')} {group['name']}")
            mapping = "" if group["release_mapping"] == "branch" else " (unmapped)"
            print(f"  {label('Branch:')} {group['branch']}{mapping}; [{group['type']}]")
            run = group["latest_run"]
            print(
                f"  {label('Sippy bucket:')} {group['sippy_release']}; "
                f"{label('result:')} {run['overall_result']}; {run['timestamp']}"
            )
            print(f"  {label('Prow:')} {run.get('url') or 'link unavailable'}")
            for test in group["tests"]:
                print(f"  {label('Test:')} {test['title']}")
                print_failure_output(test, "    ")
        else:
            print(f"\n{label('Test:')} {group['title']}")
            print(
                f"  {label('Impact:')} {group['job_count']} job(s); "
                f"{label('branches:')} {', '.join(group['branches'])}"
            )
            for occurrence in group["occurrences"]:
                mapping = (
                    "" if occurrence["release_mapping"] == "branch" else " (unmapped)"
                )
                print(
                    f"  {label('Branch:')} {occurrence['branch']}{mapping}; "
                    f"[{occurrence['job_type']}] {occurrence['job']}"
                )
                run = occurrence["latest_run"]
                print(
                    f"    {label('Sippy bucket:')} {occurrence['sippy_release']}; "
                    f"{label('result:')} {run['overall_result']}; {run['timestamp']}"
                )
                print(f"    {label('Prow:')} {run.get('url') or 'link unavailable'}")
                print_failure_output(occurrence, "    ")
    if report["errors"]:
        print("\n## Collection errors")
        for key, error in sorted(report["errors"].items()):
            print(f"  {key}: {error}")
    coverage = report["coverage"]
    print(
        f"\n{label('Jobs checked:')} {coverage['jobs']}; "
        f"{label('collection errors:')} {len(report['errors'])}"
    )
    if coverage["statuses"]:
        print(
            f"{label('Coverage warnings:')} "
            + ", ".join(
                f"{status}={count}" for status, count in coverage["statuses"].items()
            )
        )


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--catalog",
        action="append",
        required=True,
        metavar="JSON",
        help="MCO extension list JSON; repeat for multiple branches",
    )
    parser.add_argument(
        "--release", action="append", help="release branch to include; repeatable"
    )
    parser.add_argument(
        "--job-type",
        choices=JOB_TYPES,
        action="append",
        help="job type to include; repeatable",
    )
    parser.add_argument(
        "--job-contains", help="only jobs whose name contains this text"
    )
    parser.add_argument("--job-name", help="only this exact configured job name")
    parser.add_argument(
        "--group-by",
        choices=("tests", "jobs"),
        default="tests",
        help="group failures by test (default) or configured job",
    )
    parser.add_argument("--format", choices=("text", "json"), default="text")
    parser.add_argument(
        "--color",
        choices=("auto", "always", "never"),
        default="auto",
        help="ANSI bold labels in text output (default: auto)",
    )
    parser.add_argument(
        "--page-size", type=int, default=250, help="Sippy page size (1-1000)"
    )
    args = parser.parse_args(argv)
    if not 1 <= args.page_size <= 1000:
        parser.error("--page-size must be between 1 and 1000")
    try:
        catalog = load_catalog(args.catalog)
        releases = ocp_releases(request_json(SIPPY + "/api/releases"))
        if args.release and any(r not in releases for r in args.release):
            raise CollectionError(
                "Requested release is not in Sippy's numbered OCP release catalog"
            )
        jobs = extract_jobs(request_text(CONFIGURED_URL))
        if args.job_type:
            jobs = [job for job in jobs if job["type"] in args.job_type]
        if args.job_contains:
            jobs = [job for job in jobs if args.job_contains in job["name"]]
        if args.job_name:
            jobs = [job for job in jobs if args.job_name == job["name"]]
        client = SippyClient(args.page_size)
        collected = build_report(
            client, jobs, releases, set(args.release) if args.release else None
        )
        report = group_failures(collected, catalog, args.catalog)
        add_failure_outputs(report, client)
        if args.group_by == "jobs":
            report = group_failures_by_job(report)
    except CollectionError as exc:
        print(f"Error: {exc}", file=sys.stderr)
        return 1
    if args.format == "json":
        print(json.dumps(report, indent=2, ensure_ascii=False))
    else:
        print_report(report, bold=use_bold(args.color))
    return 2 if report["errors"] else 0


def cli():
    try:
        result = main()
        # Flush here so a closed pipe is handled before interpreter shutdown.
        sys.stdout.flush()
        return result
    except BrokenPipeError:
        # Prevent another broken-pipe error when Python flushes at shutdown.
        devnull = os.open(os.devnull, os.O_WRONLY)
        try:
            os.dup2(devnull, sys.stdout.fileno())
        finally:
            os.close(devnull)
        return 0


if __name__ == "__main__":
    sys.exit(cli())
