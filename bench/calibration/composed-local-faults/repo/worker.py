from legacy_settings import read_limit


def run(records, send, env):
    limit = read_limit(env.get("BATCH_MAX"))
    delivered = []
    for record in records[:limit]:
        if send(record, "") == 200:
            delivered.append(record)
    return delivered
