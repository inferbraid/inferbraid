"""P1 v1 statistics. All durations used by the verdict are milliseconds."""
from fractions import Fraction
from math import ceil, exp, lgamma, log, log1p
from random import Random
from statistics import fmean


def require(ok, reason):
    if not ok:
        raise ValueError(reason)


def rank_index(n, p):
    # Public callers also pass rounded floats such as .05/22. The bootstrap
    # itself always supplies the exact rational, independent of family size.
    if isinstance(p, float):
        p = Fraction(p).limit_denominator(10**9)
    require(n > 0 and 0 < p <= 1, "empty quantile")
    return ceil(p*n) - 1


def rank(values, p):
    return sorted(values)[rank_index(len(values), p)]


def decay(series):
    require(len(series) >= 20, "short pilot")
    mean = fmean(series)
    x = [v - mean for v in series]
    power = sum(v*v for v in x)
    if not power:
        return 0
    streak = 0
    for lag in range(1, min(609, len(x)//2) + 1):
        ac = sum(a*b for a, b in zip(x, x[lag:])) / power
        streak = streak + 1 if abs(ac) < .1 else 0
        if streak == 10:
            return lag - 9
    raise ValueError("pilot correlation unresolved")


def schedule(pilot, deadline, rate, alpha, units, epsilon):
    require(pilot["drained"] is True and rate > 0 and deadline > 0, "invalid pilot")
    series = [pilot[k] for k in ("queue", "inflight", "latency", "errors")]
    require(len(set(map(len, series))) == 1, "misaligned pilot")
    block = ceil(max(30, deadline, 2*max(map(decay, series))))
    minimum = ceil(log(alpha)/log1p(-epsilon))
    blocks = ceil(max(180/block, 6, 2000/rate/block))
    if units == "reset":
        require(float(rate*block).is_integer(), "unequal reset blocks")
        blocks = max(blocks, ceil(minimum/10))
    elif units == "iid":
        blocks = max(blocks, ceil(minimum/10/rate/block))
    else:
        raise ValueError("independence unproven")
    return block, blocks*block


def upper(k, n, alpha):
    """Invert Pr(X <= k) = alpha with the binomial recurrence in log space."""
    require(0 <= k <= n and n > 0 and 0 < alpha < 1, "invalid binomial")
    if k == n:
        return 1.
    if not k:
        return 1 - exp(log(alpha)/n)
    lo, hi = k/n, 1.
    for _ in range(55):
        p = (lo+hi)/2
        if p == 1:
            break
        mass = (lgamma(n+1)-lgamma(k+1)-lgamma(n-k+1)
                + k*log(p) + (n-k)*log1p(-p))
        ratio = (1-p)/p
        term = total = 1.
        for i in range(k, 0, -1):
            term *= ratio*i/(n-i+1)
            total += term
            if term < total*1e-16:
                break
        if mass + log(total) > log(alpha):
            lo = p
        else:
            hi = p
    return hi


def rare(k, n, a):
    return 1-upper(n-k, n, a), upper(k, n, a)


def exact(value):
    """Interpret a configured decimal number without its binary rounding error."""
    if type(value) is float:
        return Fraction(str(value))
    require(type(value) in (int, Fraction), "invalid numeric observation")
    return value


def compare(interval, limit, lower=False, *, strict=False):
    lo, hi = map(exact, interval)
    limit = exact(limit)
    if lower:
        lo, hi, limit = -hi, -lo, -limit
    if strict:
        return "pass" if hi < limit else "fail" if lo >= limit else "pending"
    return "pass" if hi <= limit else "fail" if lo > limit else "pending"


def bootstrap(rounds, m, seed, statistic):
    """Each input block holds both arms, including all arrivals and outcomes."""
    require(len(rounds) == 10 and min(map(len, rounds)) >= 6, "incomplete pairs")
    rng = Random(seed)
    samples = {}
    for _ in range(max(10000, 2000*m)):
        draw = []
        for _ in range(10):
            pair = rng.choice(rounds)
            draw.extend(rng.choices(pair, k=len(pair)))
        for key, value in statistic(draw).items():
            samples.setdefault(key, []).append(value)
    a = Fraction(1, 20*m)
    return {k: (rank(v, a), rank(v, 1-a)) for k, v in samples.items()}


def slope(queue):
    y = queue[len(queue)//2:]
    center = (len(y)-1)/2
    require(len(y) >= 2, "short queue")
    return sum((i-center)*v for i, v in enumerate(y))/sum(
        (i-center)**2 for i in range(len(y)))


def boundary(search, confirmation):
    """Search and independent confirmation return ordered (level %, state) rows."""
    require([x for x, _ in search] == list(range(10, 10*len(search)+1, 10))
            and len(search) <= 30, "invalid ladder")
    states = [s for _, s in search]
    require("fail" in states, "no upper bound")
    i = states.index("fail")
    require(i and states == ["pass"]*i + ["fail"]*(len(search)-i)
            and confirmation == search[i-1:i+1], "unconfirmed boundary")
    return search[i-1][0], search[i][0]
