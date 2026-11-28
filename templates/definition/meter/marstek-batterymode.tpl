{{- define "marstek-batterymode-evcc" }}
    set:
      source: sequence
      set:
      # Restore Max Charge Power
      - source: const
        value: {{ .maxchargepower }}
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 44002 # Max Charge Power
            type: writesingle
            decode: uint16
      # Restore Max Discharge Power, also needed to pass own PV through in holddischarge
      - source: const
        value: {{ .maxdischargepower }}
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 44003 # Max Discharge Power
            type: writesingle
            decode: uint16
      # Enable RS485 Control Mode, evcc sets the power each cycle
      - source: const
        value: 21930
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 42000 # RS485 Control Mode = Enabled
            type: writesingle
            decode: uint16
      # Stop until the next power setpoint
      - source: const
        value: 0
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 42010 # Force Charge/Discharge = Stop
            type: writesingle
            decode: uint16
{{- end }}

{{- define "marstek-batterypower" }}
chargePower:
  source: sequence
  set:
  # Enable RS485 Control Mode, also after a device restart
  - source: const
    value: 21930
    set:
      source: modbus
      {{- include "modbus" . | indent 6 }}
      register:
        address: 42000 # RS485 Control Mode = Enabled
        type: writesingle
        decode: uint16
  - source: ifelse
    if:
      source: sequence
      set:
      - source: const
        value: 1
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 42010 # Force Charge/Discharge = Charge
            type: writesingle
            decode: uint16
      - source: modbus
        {{- include "modbus" . | indent 8 }}
        register:
          address: 42020 # Forcible Charge Power
          type: writesingle
          decode: uint16
    else:
      source: const
      value: 0
      set:
        source: modbus
        {{- include "modbus" . | indent 8 }}
        register:
          address: 42010 # Force Charge/Discharge = Stop
          type: writesingle
          decode: uint16
dischargePower:
  source: sequence
  set:
  # Enable RS485 Control Mode, also after a device restart
  - source: const
    value: 21930
    set:
      source: modbus
      {{- include "modbus" . | indent 6 }}
      register:
        address: 42000 # RS485 Control Mode = Enabled
        type: writesingle
        decode: uint16
  - source: ifelse
    if:
      source: sequence
      set:
      - source: const
        value: 2
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 42010 # Force Charge/Discharge = Discharge
            type: writesingle
            decode: uint16
      - source: modbus
        {{- include "modbus" . | indent 8 }}
        register:
          address: 42021 # Forcible Discharge Power
          type: writesingle
          decode: uint16
    else:
      source: const
      value: 0
      set:
        source: modbus
        {{- include "modbus" . | indent 8 }}
        register:
          address: 42010 # Force Charge/Discharge = Stop
          type: writesingle
          decode: uint16
{{- end }}

{{- define "marstek-batterymode" }}
batterymode:
  source: switch
  switch:
  - case: 1 # normal
    {{- if eq (toString .work_mode_normal) "evcc" }}
    {{- include "marstek-batterymode-evcc" . }}
    {{- else }}
    set:
      source: sequence
      set:
      # Restore Max Charge Power
      - source: const
        value: {{ .maxchargepower }}
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 44002 # Max Charge Power
            type: writesingle
            decode: uint16
      # Restore Max Discharge Power
      - source: const
        value: {{ .maxdischargepower }}
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 44003 # Max Discharge Power
            type: writesingle
            decode: uint16
      # Enable RS485 Control Mode
      - source: const
        value: 21930
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 42000 # RS485 Control Mode = Enabled
            type: writesingle
            decode: uint16
      # Set User Work Mode
      - source: const
        value: {{ .work_mode_normal }}
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 43000 # User Work Mode
            type: writesingle
            decode: uint16
      # Disable RS485 Control Mode
      - source: const
        value: 21947
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 42000 # RS485 Control Mode = Disabled
            type: writesingle
            decode: uint16
    {{- end }}
  - case: 2 # holddischarge -> no discharging, charging allowed
    {{- if eq (toString .work_mode_normal) "evcc" }}
    {{- include "marstek-batterymode-evcc" . }}
    {{- else }}
    set:
      source: sequence
      set:
      # Restore Max Charge Power
      - source: const
        value: {{ .maxchargepower }}
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 44002 # Max Charge Power
            type: writesingle
            decode: uint16
      # Set Max Discharge Power to 0 to prevent discharging
      - source: const
        value: 0
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 44003 # Max Discharge Power
            type: writesingle
            decode: uint16
      # Enable RS485 Control Mode
      - source: const
        value: 21930
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 42000 # RS485 Control Mode = Enabled
            type: writesingle
            decode: uint16
      # Set User Work Mode
      - source: const
        value: {{ .work_mode_normal }}
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 43000 # User Work Mode
            type: writesingle
            decode: uint16
      # Disable RS485 Control Mode
      - source: const
        value: 21947
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 42000 # RS485 Control Mode = Disabled
            type: writesingle
            decode: uint16
    {{- end }}
  - case: 3 # charge
    set:
      source: sequence
      set:
      # Restore Max Charge Power
      - source: const
        value: {{ .maxchargepower }}
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 44002 # Max Charge Power
            type: writesingle
            decode: uint16
      # Enable RS485 Control Mode
      - source: const
        value: 21930
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 42000 # RS485 Control Mode = Enabled
            type: writesingle
            decode: uint16
      # Set Force Charge/Discharge to Charge
      - source: const
        value: 1
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 42010 # Force Charge/Discharge = Charge
            type: writesingle
            decode: uint16
      # Set Forcible Charge Power
      - source: const
        value: {{ .maxchargepower }}
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 42020 # Forcible Charge Power
            type: writesingle
            decode: uint16
  # Do not disable RS485 Control Mode because it will reset the device and let it charge/discharge again
  - case: 4 # holdcharge -> no charging, discharging allowed
    {{- if eq (toString .work_mode_normal) "evcc" }}
    {{- include "marstek-batterymode-evcc" . }}
    {{- else }}
    set:
      source: sequence
      set:
      # Set Max Charge Power to 0 to prevent charging
      - source: const
        value: 0
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 44002 # Max Charge Power
            type: writesingle
            decode: uint16
      # Restore Max Discharge Power
      - source: const
        value: {{ .maxdischargepower }}
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 44003 # Max Discharge Power
            type: writesingle
            decode: uint16
      # Enable RS485 Control Mode
      - source: const
        value: 21930
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 42000 # RS485 Control Mode = Enabled
            type: writesingle
            decode: uint16
      # Set User Work Mode
      - source: const
        value: {{ .work_mode_normal }}
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 43000 # User Work Mode
            type: writesingle
            decode: uint16
      # Disable RS485 Control Mode
      - source: const
        value: 21947
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 42000 # RS485 Control Mode = Disabled
            type: writesingle
            decode: uint16
    {{- end }}
  # Do not disable RS485 Control Mode because it will reset the device and let it charge/discharge again
  - case: 5 # discharge -> forced discharge to grid (feed-in arbitrage)
    set:
      source: sequence
      set:
      # Restore Max Discharge Power
      - source: const
        value: {{ .maxdischargepower }}
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 44003 # Max Discharge Power
            type: writesingle
            decode: uint16
      # Enable RS485 Control Mode
      - source: const
        value: 21930
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 42000 # RS485 Control Mode = Enabled
            type: writesingle
            decode: uint16
      # Set Force Charge/Discharge to Discharge
      - source: const
        value: 2
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 42010 # Force Charge/Discharge = Discharge
            type: writesingle
            decode: uint16
      # Set Forcible Discharge Power
      - source: const
        value: {{ .maxdischargepower }}
        set:
          source: modbus
          {{- include "modbus" . | indent 10 }}
          register:
            address: 42021 # Forcible Discharge Power
            type: writesingle
            decode: uint16
{{- end }}
