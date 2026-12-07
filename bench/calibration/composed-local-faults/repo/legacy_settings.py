def read_limit(env, name, fallback):
    """The deployed legacy settings API takes a mapping, key and fallback."""
    value = env.get(name, "")
    return int(value) if value.isdecimal() and int(value) > 0 else fallback
