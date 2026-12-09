function wl
    if test "$argv[1]" = cd
        set -l destination (command wl $argv | string collect)
        or return 1
        builtin cd -- "$destination"
    else
        command wl $argv
    end
end
